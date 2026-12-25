package mcpservers

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/versioned"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

var (
	ErrNotFound    = errors.New("mcpservers: server not found")
	ErrConflict    = errors.New("mcpservers: a server with this id already exists")
	ErrInvalidID   = errors.New("mcpservers: invalid server id")
	ErrInvalidSpec = errors.New("mcpservers: invalid server spec")
)

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)

func NormalizeID(id string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(id))
	if !idRE.MatchString(n) {
		return "", ErrInvalidID
	}
	return n, nil
}

type Spec struct {
	ServerID    string
	DisplayName string
	Source      string
	Transport   string
	Command     string
	Args        []string
	URL         string
	Env         map[string]string
	Secrets     map[string]string
	AuthType    string
	Package     string
}

type ManagedServer struct {
	ID          string            `json:"id"`
	UserID      string            `json:"user_id"`
	ServerID    string            `json:"server_id"`
	DisplayName string            `json:"display_name"`
	Source      string            `json:"source"`
	Transport   string            `json:"transport"`
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	URL         string            `json:"url,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	SecretKeys  []string          `json:"secret_keys"`
	AuthType    string            `json:"auth_type,omitempty"`
	Package     string            `json:"package,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

const tableServers = "managed_mcp_servers"

// WatchTables makes the servers kept in memory follow their changes on every instance. It comes before the database is
// opened.
func WatchTables() { db.WatchKeys(tableServers, "user_id") }

type Store struct {
	db     *gorm.DB
	sealer *mcpoauth.Sealer
	known  versioned.Table[[]installation]
}

func NewStore(conn *gorm.DB, sealer *mcpoauth.Sealer) *Store {
	return &Store{db: conn, sealer: sealer}
}

func secretKeys(secrets map[string]string) []string {
	out := make([]string, 0, len(secrets))
	for k := range secrets {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *Store) toView(r models.ManagedMCPServer) ManagedServer {
	secrets, _ := s.openSecrets(r.Secrets)
	return view(r, secrets)
}

func view(r models.ManagedMCPServer, secrets map[string]string) ManagedServer {
	return ManagedServer{
		ID: r.ID, UserID: r.UserID, ServerID: r.ServerID, DisplayName: r.DisplayName,
		Source: r.Source, Transport: r.Transport, Command: r.Command, Args: r.Args,
		URL: r.URL, Env: r.Env, SecretKeys: secretKeys(secrets), AuthType: r.AuthType,
		Package: r.Package, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func (s *Store) sealSecrets(secrets map[string]string) ([]byte, error) {
	if len(secrets) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(secrets)
	if err != nil {
		return nil, err
	}
	enc, err := s.sealer.Seal(raw)
	if err != nil {
		return nil, err
	}
	return []byte(enc), nil
}

func (s *Store) openSecrets(sealed []byte) (map[string]string, error) {
	if len(sealed) == 0 {
		return map[string]string{}, nil
	}
	raw, err := s.sealer.Open(string(sealed))
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func validate(spec *Spec) (string, error) {
	id, err := NormalizeID(spec.ServerID)
	if err != nil {
		return "", err
	}
	transport := strings.TrimSpace(spec.Transport)
	if transport == "" {
		transport = "stdio"
	}
	switch transport {
	case "stdio":
		if strings.TrimSpace(spec.Command) == "" {
			return "", ErrInvalidSpec
		}
	case "streamable_http", "sse", "http":
		if strings.TrimSpace(spec.URL) == "" {
			return "", ErrInvalidSpec
		}
		if transport == "http" {
			transport = "streamable_http"
		}
	default:
		return "", ErrInvalidSpec
	}
	spec.ServerID = id
	spec.Transport = transport
	return id, nil
}

func (s *Store) Install(ctx context.Context, userID string, spec Spec) (ManagedServer, error) {
	id, err := validate(&spec)
	if err != nil {
		return ManagedServer{}, err
	}
	if strings.Contains(id, "__") || strings.HasSuffix(id, "_") {
		// The tools are named mcp_<server>__<tool>: none of this server's could be called.
		return ManagedServer{}, ErrInvalidID
	}
	taken, err := s.exists(ctx, userID, id)
	if err != nil {
		return ManagedServer{}, err
	}
	if taken {
		return ManagedServer{}, ErrConflict
	}
	sealed, err := s.sealSecrets(spec.Secrets)
	if err != nil {
		return ManagedServer{}, err
	}
	now := time.Now().UTC()
	row := models.ManagedMCPServer{
		ID: uuid.NewString(), UserID: userID, ServerID: id,
		DisplayName: strings.TrimSpace(spec.DisplayName), Source: spec.Source,
		Transport: spec.Transport, Command: strings.TrimSpace(spec.Command), Args: spec.Args,
		URL: strings.TrimSpace(spec.URL), Env: spec.Env, Secrets: sealed,
		AuthType: spec.AuthType, Package: spec.Package, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.write(ctx, userID, func(tx *gorm.DB) error { return tx.Create(&row).Error }); err != nil {
		return ManagedServer{}, err
	}
	return s.toView(row), nil
}

func (s *Store) List(ctx context.Context, userID string) ([]ManagedServer, error) {
	all, err := s.installed(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]ManagedServer, len(all))
	for i := range all {
		out[i] = all[i].view()
	}
	return out, nil
}

func (s *Store) Get(ctx context.Context, userID, serverID string) (ManagedServer, bool, error) {
	srv, found, err := s.find(ctx, userID, serverID)
	if err != nil || !found {
		return ManagedServer{}, found, err
	}
	return srv.view(), true, nil
}

// installation is a server of a user as memory keeps it. It is shared by its readers, who get copies.
type installation struct {
	server     ManagedServer
	secrets    map[string]string
	secretsErr error
}

func (i installation) view() ManagedServer {
	v := i.server
	v.Args, v.Env, v.SecretKeys = slices.Clone(v.Args), maps.Clone(v.Env), slices.Clone(v.SecretKeys)
	return v
}

// installed reads all the servers of a user, the last changed first, and answers from memory while none has changed:
// it is asked at each call to a tool. A user who has none is remembered too.
func (s *Store) installed(ctx context.Context, userID string) ([]installation, error) {
	remember, version := db.VersionsTrusted(s.db), db.KeyVersion(tableServers, userID)
	if remember {
		if all, ok := s.known.Get(userID, version); ok {
			return all, nil
		}
	}
	var rows []models.ManagedMCPServer
	if err := s.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("updated_at DESC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	all := make([]installation, len(rows))
	for i, r := range rows {
		secrets, err := s.openSecrets(r.Secrets)
		all[i] = installation{server: view(r, secrets), secrets: secrets, secretsErr: err}
	}
	if remember {
		s.known.Put(userID, version, all)
	}
	return all, nil
}

func (s *Store) find(ctx context.Context, userID, serverID string) (installation, bool, error) {
	id, err := NormalizeID(serverID)
	if err != nil {
		return installation{}, false, nil
	}
	all, err := s.installed(ctx, userID)
	if err != nil {
		return installation{}, false, err
	}
	for i := range all {
		if all[i].server.ServerID == id {
			return all[i], true, nil
		}
	}
	return installation{}, false, nil
}

func (s *Store) write(ctx context.Context, userID string, write func(*gorm.DB) error) error {
	return db.WriteKey(s.db.WithContext(ctx), tableServers, userID, write)
}

type Patch struct {
	DisplayName *string
	Transport   *string
	Command     *string
	Args        *[]string
	URL         *string
	Env         *map[string]string
	Secrets     *map[string]string
	AuthType    *string
}

func (s *Store) Update(ctx context.Context, userID, serverID string, p Patch) (ManagedServer, error) {
	row, found, err := s.row(ctx, userID, serverID)
	if err != nil {
		return ManagedServer{}, err
	}
	if !found {
		return ManagedServer{}, ErrNotFound
	}
	if p.DisplayName != nil {
		row.DisplayName = strings.TrimSpace(*p.DisplayName)
	}
	if p.Transport != nil {
		row.Transport = strings.TrimSpace(*p.Transport)
	}
	if p.Command != nil {
		row.Command = strings.TrimSpace(*p.Command)
	}
	if p.Args != nil {
		row.Args = *p.Args
	}
	if p.URL != nil {
		row.URL = strings.TrimSpace(*p.URL)
	}
	if p.Env != nil {
		row.Env = *p.Env
	}
	if p.AuthType != nil {
		row.AuthType = strings.TrimSpace(*p.AuthType)
	}
	if p.Secrets != nil {
		sealed, err := s.sealSecrets(*p.Secrets)
		if err != nil {
			return ManagedServer{}, err
		}
		row.Secrets = sealed
	}
	check := Spec{ServerID: row.ServerID, Transport: row.Transport, Command: row.Command, URL: row.URL}
	if _, err := validate(&check); err != nil {
		return ManagedServer{}, err
	}
	row.Transport = check.Transport
	row.UpdatedAt = time.Now().UTC()
	if err := s.write(ctx, userID, func(tx *gorm.DB) error { return tx.Save(&row).Error }); err != nil {
		return ManagedServer{}, err
	}
	return s.toView(row), nil
}

func (s *Store) Delete(ctx context.Context, userID, serverID string) error {
	id, err := NormalizeID(serverID)
	if err != nil {
		return ErrNotFound
	}
	return s.write(ctx, userID, func(tx *gorm.DB) error {
		res := tx.Where("user_id = ? AND server_id = ?", userID, id).Delete(&models.ManagedMCPServer{})
		if res.Error == nil && res.RowsAffected == 0 {
			return ErrNotFound
		}
		return res.Error
	})
}

func (s *Store) Reveal(ctx context.Context, userID, serverID string) (ManagedServer, map[string]string, bool, error) {
	srv, found, err := s.find(ctx, userID, serverID)
	if err != nil || !found {
		return ManagedServer{}, nil, found, err
	}
	if srv.secretsErr != nil {
		return ManagedServer{}, nil, true, srv.secretsErr
	}
	return srv.view(), maps.Clone(srv.secrets), true, nil
}

func (s *Store) row(ctx context.Context, userID, serverID string) (models.ManagedMCPServer, bool, error) {
	id, err := NormalizeID(serverID)
	if err != nil {
		return models.ManagedMCPServer{}, false, nil
	}
	var row models.ManagedMCPServer
	err = s.db.WithContext(ctx).
		Where("user_id = ? AND server_id = ?", userID, id).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return models.ManagedMCPServer{}, false, nil
	}
	if err != nil {
		return models.ManagedMCPServer{}, false, err
	}
	return row, true, nil
}

func (s *Store) exists(ctx context.Context, userID, serverID string) (bool, error) {
	var count int64
	if err := s.db.WithContext(ctx).Model(&models.ManagedMCPServer{}).
		Where("user_id = ? AND server_id = ?", userID, serverID).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}
