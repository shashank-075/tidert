package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"gorm.io/gorm"
)

const (
	changesChannel     = "tide_changes"
	changesLockKey     = 7364021190
	changesRetryMin    = 250 * time.Millisecond
	changesRetryMax    = 10 * time.Second
	changesInstallWait = 30 * time.Second
)

var (
	watchedMu     sync.Mutex
	watchedTables = map[string]bool{}
	identPattern  = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
)

func WatchTables(tables ...string) {
	watchedMu.Lock()
	defer watchedMu.Unlock()
	for _, t := range tables {
		watchedTables[t] = true
	}
}

type changeFeed struct {
	dsn    string
	filter *absenceFilter
	logger *slog.Logger
	tables map[string][]string
	// silence is how long the feed may say nothing before its connection has to answer, within answer.
	silence, answer time.Duration
}

type change struct {
	Table  string         `json:"t"`
	Op     string         `json:"o"`
	Values map[string]any `json:"v"`
}

func (f *absenceFilter) watchedColumns() map[string][]string {
	out := map[string][]string{}
	for table, cols := range f.columns {
		for name := range cols {
			out[table] = append(out[table], name)
		}
		sort.Strings(out[table])
	}
	watchedMu.Lock()
	defer watchedMu.Unlock()
	for table := range watchedTables {
		if _, ok := out[table]; !ok {
			out[table] = nil
		}
		if k := keysOf(table); k != nil && !slices.Contains(out[table], k.column) {
			out[table] = append(out[table], k.column)
		}
	}
	return out
}

func startChangeFeed(root *gorm.DB, f *absenceFilter, dsn string, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	feed := &changeFeed{dsn: dsn, filter: f, logger: logger, tables: f.watchedColumns(), silence: changesSilence, answer: changesAnswer}
	ctx, cancel := context.WithTimeout(context.Background(), changesInstallWait)
	err := feed.install(ctx, root)
	cancel()
	if err != nil {
		logger.Warn("db: change notifications are off, every read goes to the database", slog.String("err", err.Error()))
		return
	}
	ready := make(chan struct{})
	safego.Go("db.listen", func() { feed.listen(ready) })
	select {
	case <-ready:
	case <-time.After(changesInstallWait):
		logger.Warn("db: change notifications not ready yet, reads go to the database until they are")
	}
}

func (c *changeFeed) install(ctx context.Context, root *gorm.DB) error {
	return root.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", changesLockKey).Error; err != nil {
			return err
		}
		if err := tx.Exec(`CREATE OR REPLACE FUNCTION tide_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
	r jsonb;
	vals jsonb := '{}'::jsonb;
	i int;
BEGIN
	IF TG_OP = 'DELETE' THEN
		r := to_jsonb(OLD);
	ELSE
		r := to_jsonb(NEW);
	END IF;
	FOR i IN 0 .. TG_NARGS - 1 LOOP
		vals := vals || jsonb_build_object(TG_ARGV[i], r -> TG_ARGV[i]);
	END LOOP;
	PERFORM pg_notify('` + changesChannel + `', jsonb_build_object('t', TG_TABLE_NAME, 'o', TG_OP, 'v', vals)::text);
	RETURN NULL;
END
$$`).Error; err != nil {
			return err
		}
		for table, cols := range c.tables {
			if !identPattern.MatchString(table) {
				return fmt.Errorf("table name %q", table)
			}
			var exists bool
			if err := tx.Raw("SELECT to_regclass(?) IS NOT NULL", "public."+table).Scan(&exists).Error; err != nil {
				return err
			}
			if !exists {
				c.filter.blindTable(table)
				continue
			}
			args := make([]string, 0, len(cols))
			for _, col := range cols {
				if !identPattern.MatchString(col) {
					return fmt.Errorf("column name %q", col)
				}
				args = append(args, "'"+col+"'")
			}
			if err := tx.Exec("DROP TRIGGER IF EXISTS tide_changed ON " + table).Error; err != nil {
				return err
			}
			if err := tx.Exec("CREATE TRIGGER tide_changed AFTER INSERT OR UPDATE OR DELETE ON " + table + " FOR EACH ROW EXECUTE FUNCTION tide_changed(" + strings.Join(args, ", ") + ")").Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *changeFeed) listen(ready chan struct{}) {
	wait := changesRetryMin
	started := sync.OnceFunc(func() { close(ready) })
	for {
		err := c.session(func() {
			wait = changesRetryMin
			started()
		})
		c.filter.forget()
		started()
		if err != nil {
			c.logger.Warn("db: change notifications interrupted, reads go to the database until they resume", slog.String("err", err.Error()))
		}
		time.Sleep(wait)
		wait = min(wait*2, changesRetryMax)
	}
}

// A connection that hangs without closing would leave revoked keys and tokens in use on this node.
var (
	changesSilence = 10 * time.Second
	changesAnswer  = 5 * time.Second
)

func (c *changeFeed) session(onReady func()) error {
	ctx := context.Background()
	opening, cancel := context.WithTimeout(ctx, changesInstallWait)
	defer cancel()
	conn, err := pgx.Connect(opening, c.dsn)
	if err != nil {
		return err
	}
	defer func() {
		closing, cancel := context.WithTimeout(ctx, c.answer)
		defer cancel()
		_ = conn.Close(closing)
	}()
	if _, err := conn.Exec(opening, "LISTEN "+changesChannel); err != nil {
		return err
	}
	if _, err := within(ctx, c.answer, func(ctx context.Context) (struct{}, error) { return struct{}{}, c.hears(ctx, conn) }); err != nil {
		return err
	}
	c.filter.armed.Store(true)
	onReady()
	for {
		n, err := within(ctx, c.silence, conn.WaitForNotification)
		switch {
		case err == nil:
			c.apply(n.Payload)
		case pgconn.Timeout(err) && !conn.IsClosed():
			if _, err := within(ctx, c.answer, func(ctx context.Context) (struct{}, error) { return struct{}{}, conn.Ping(ctx) }); err != nil {
				return fmt.Errorf("the connection no longer answers: %w", err)
			}
		default:
			return err
		}
	}
}

func within[T any](ctx context.Context, d time.Duration, do func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return do(ctx)
}

// hears checks that what another connection announces arrives: through a pooler that shares connections it never does.
func (c *changeFeed) hears(ctx context.Context, conn *pgx.Conn) error {
	channel := changesChannel + "_" + strings.ToLower(rand.Text())
	if _, err := conn.Exec(ctx, "LISTEN "+channel); err != nil {
		return err
	}
	if err := c.filter.root.WithContext(ctx).Exec("SELECT pg_notify(?, '')", channel).Error; err != nil {
		return err
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return fmt.Errorf("another connection's notification did not arrive: %w", err)
		}
		if n.Channel == channel {
			_, err := conn.Exec(ctx, "UNLISTEN "+channel)
			return err
		}
		c.apply(n.Payload)
	}
}

func (c *changeFeed) apply(payload string) {
	var ch change
	if json.Unmarshal([]byte(payload), &ch) != nil || ch.Table == "" {
		untrackedWrite.Add(1)
		return
	}
	// A notification from a trigger older than the operation field counts as an update.
	bumpTableOp(ch.Table, ch.Op == "INSERT")
	if k := keysOf(ch.Table); k != nil {
		// A trigger installed by an older version does not name the key.
		if key, ok := ch.Values[k.column].(string); ok {
			keyChanged(ch.Table, key)
		} else {
			everyKeyChanged(ch.Table)
		}
	}
	cols := c.filter.columns[ch.Table]
	for name, value := range ch.Values {
		if column := cols[name]; column != nil {
			if s, ok := value.(string); ok {
				column.add(s)
			} else if value != nil {
				column.add(value)
			}
		}
	}
}

// forget drops what the feed taught, when it stops. Every version moves once,
// as it stops: what was cached may have changed meanwhile. While it is down the
// versions are not trusted, so nothing is cached; a failed reconnection does
// not move them again, which would empty the caches of the other databases.
func (f *absenceFilter) forget() {
	wasArmed := f.armed.Swap(false)
	for _, cols := range f.columns {
		for _, c := range cols {
			c.mu.Lock()
			c.loaded, c.off, c.values = false, false, map[string]struct{}{}
			c.mu.Unlock()
		}
	}
	if wasArmed {
		untrackedWrite.Add(1)
	}
}

func (f *absenceFilter) blindTable(table string) {
	for _, c := range f.columns[table] {
		c.mu.Lock()
		c.blind = true
		c.mu.Unlock()
	}
}

// VersionsTrusted says whether the table versions of conn follow every write to
// it: its writes are counted (Open, TrackVersions) and, on Postgres, the other
// nodes' writes reach this one.
func VersionsTrusted(conn *gorm.DB) bool {
	if conn == nil || conn.Config == nil || conn.Dialector == nil {
		return false
	}
	if _, ok := trackedConfigs.Load(conn.Config); !ok {
		return false
	}
	if conn.Dialector.Name() == "sqlite" {
		return true
	}
	f, ok := conn.Config.Plugins[absencePlugin].(*absenceFilter)
	return ok && f.dsn != "" && f.armed.Load()
}
