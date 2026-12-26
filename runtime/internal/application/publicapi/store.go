// Package publicapi stores the projects a creator publishes to end users
// (TideRT as the backend of their own interface): the projects themselves,
// their pk_/sk_ keys and their end users. End users are never TideRT accounts.
package publicapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

var (
	ErrNotFound = errors.New("publicapi: not found")
	ErrBadInput = errors.New("publicapi: bad input")
	ErrDisabled = errors.New("publicapi: disabled")
)

const (
	KeyPublic = "pk"
	KeySecret = "sk"

	UserManaged = "managed"
	UserToken   = "token"
	UserGuest   = "guest"
)

type Store struct{ db *gorm.DB }

func New(db *gorm.DB) *Store { return &Store{db: db} }

// EndUserPrincipal is the identity an end user acts under. The "eu_" prefix can
// never collide with a TideRT account id.
func EndUserPrincipal(u *models.PublicEndUser) string { return "eu_" + u.ID }

func (s *Store) CreateProject(ctx context.Context, ownerScope, createdBy, name string) (*models.PublicProject, error) {
	name = strings.TrimSpace(name)
	if ownerScope == "" || name == "" {
		return nil, ErrBadInput
	}
	p := &models.PublicProject{
		ID: uuid.NewString(), OwnerScope: ownerScope, Name: name,
		Agents: "[]", Origins: "[]", Settings: "{}", CreatedBy: createdBy,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := s.db.WithContext(ctx).Create(p).Error; err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Store) ListProjects(ctx context.Context, ownerScope string) ([]models.PublicProject, error) {
	var out []models.PublicProject
	err := s.db.WithContext(ctx).Where("owner_scope = ?", ownerScope).Order("created_at").Find(&out).Error
	return out, err
}

func (s *Store) GetProject(ctx context.Context, ownerScope, id string) (*models.PublicProject, error) {
	var p models.PublicProject
	err := s.db.WithContext(ctx).First(&p, "id = ? AND owner_scope = ?", id, ownerScope).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &p, err
}

type ProjectPatch struct {
	Name     *string
	Enabled  *bool
	Agents   *[]string
	Origins  *[]string
	Settings *json.RawMessage
}

func (s *Store) UpdateProject(ctx context.Context, ownerScope, id string, p ProjectPatch) (*models.PublicProject, error) {
	if _, err := s.GetProject(ctx, ownerScope, id); err != nil {
		return nil, err
	}
	upd := map[string]any{"updated_at": time.Now()}
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if n == "" {
			return nil, ErrBadInput
		}
		upd["name"] = n
	}
	if p.Enabled != nil {
		upd["enabled"] = *p.Enabled
	}
	if p.Agents != nil {
		b, _ := json.Marshal(cleanList(*p.Agents))
		upd["agents"] = string(b)
	}
	if p.Origins != nil {
		origins := make([]string, 0, len(*p.Origins))
		for _, o := range *p.Origins {
			n, err := NormalizeOrigin(o)
			if err != nil {
				return nil, err
			}
			origins = append(origins, n)
		}
		b, _ := json.Marshal(cleanList(origins))
		upd["origins"] = string(b)
	}
	if p.Settings != nil {
		if !json.Valid(*p.Settings) || !validSettings(*p.Settings) {
			return nil, ErrBadInput
		}
		upd["settings"] = string(*p.Settings)
	}
	if err := s.db.WithContext(ctx).Model(&models.PublicProject{}).Where("id = ?", id).Updates(upd).Error; err != nil {
		return nil, err
	}
	return s.GetProject(ctx, ownerScope, id)
}

// DeleteProject removes the project with its keys and end users.
func (s *Store) DeleteProject(ctx context.Context, ownerScope, id string) error {
	if _, err := s.GetProject(ctx, ownerScope, id); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("project_id = ?", id).Delete(&models.PublicProjectKey{}).Error; err != nil {
			return err
		}
		if err := tx.Where("project_id = ?", id).Delete(&models.PublicEndUser{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&models.PublicProject{}).Error
	})
}

// CreateKey mints a pk_ or sk_ key. The raw key is returned once; only its hash
// is stored.
func (s *Store) CreateKey(ctx context.Context, ownerScope, projectID, kind string) (string, *models.PublicProjectKey, error) {
	if kind != KeyPublic && kind != KeySecret {
		return "", nil, ErrBadInput
	}
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return "", nil, err
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", nil, err
	}
	raw := kind + "_" + hex.EncodeToString(buf)
	k := &models.PublicProjectKey{
		ID: uuid.NewString(), ProjectID: projectID, Kind: kind,
		Prefix: raw[:12], Hash: hashKey(raw), CreatedAt: time.Now(),
	}
	if err := s.db.WithContext(ctx).Create(k).Error; err != nil {
		return "", nil, err
	}
	return raw, k, nil
}

func (s *Store) ListKeys(ctx context.Context, ownerScope, projectID string) ([]models.PublicProjectKey, error) {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return nil, err
	}
	var out []models.PublicProjectKey
	err := s.db.WithContext(ctx).Where("project_id = ?", projectID).Order("created_at").Find(&out).Error
	return out, err
}

func (s *Store) RevokeKey(ctx context.Context, ownerScope, projectID, keyID string) error {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return err
	}
	res := s.db.WithContext(ctx).Model(&models.PublicProjectKey{}).
		Where("id = ? AND project_id = ? AND revoked_at IS NULL", keyID, projectID).
		Update("revoked_at", time.Now())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ResolveKey maps a raw key to its project (system use, no owner check). A
// revoked key, an unknown key or a disabled project all resolve to an error.
func (s *Store) ResolveKey(ctx context.Context, raw string) (*models.PublicProject, string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, KeyPublic+"_") && !strings.HasPrefix(raw, KeySecret+"_") {
		return nil, "", ErrNotFound
	}
	hash := hashKey(raw)
	l, version, mem := remember(s.db, tableKeys)
	k, hit := keyEntry{}, false
	if mem {
		k, hit = l.keys.Get(hash, version)
	}
	if !hit {
		var row models.PublicProjectKey
		err := s.db.WithContext(ctx).First(&row, "hash = ? AND revoked_at IS NULL", hash).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, "", ErrNotFound
		}
		if err != nil {
			return nil, "", err
		}
		k = keyEntry{projectID: row.ProjectID, kind: row.Kind}
		if mem {
			l.keys.Put(hash, version, k)
		}
	}
	p, err := s.projectRow(ctx, k.projectID)
	if err != nil {
		return nil, "", ErrNotFound
	}
	if !p.Enabled {
		return nil, "", ErrDisabled
	}
	return p, k.kind, nil
}

// ProjectByID loads a project without an owner check (system use: an end-user
// token already names its project). A disabled project is ErrDisabled.
func (s *Store) ProjectByID(ctx context.Context, id string) (*models.PublicProject, error) {
	p, err := s.projectRow(ctx, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !p.Enabled {
		return nil, ErrDisabled
	}
	return p, nil
}

// EndUserByID loads one end user of a project (system use). Blocked is ErrDisabled.
func (s *Store) EndUserByID(ctx context.Context, projectID, id string) (*models.PublicEndUser, error) {
	u, err := s.endUserRow(ctx, id)
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && u.ProjectID != projectID {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, ErrDisabled
	}
	return u, nil
}

// AgentsOf lists the apps a project exposes to its end users.
func AgentsOf(p *models.PublicProject) []string { return decodeList(p.Agents) }

var externalIDRe = regexp.MustCompile(`^[A-Za-z0-9._:@+-]{1,128}$`)

// ValidExternalID: the ids a creator's server names its users with.
func ValidExternalID(id string) bool { return externalIDRe.MatchString(id) }

func validEmail(email string) bool {
	if email == "" {
		return true
	}
	a, err := mail.ParseAddress(email)
	return err == nil && a.Address == email && len(email) <= 254
}

// GuestExternalID: a guest is known by a hash of the secret its device keeps, so
// the secret itself is never stored nor shown (users list, billing, logs).
func GuestExternalID(deviceSecret string) string {
	sum := sha256.Sum256([]byte("tide/guest/v1\x00" + deviceSecret))
	return "guest:" + hex.EncodeToString(sum[:])
}

// FindEndUser looks an end user up by its external id, without creating it.
func (s *Store) FindEndUser(ctx context.Context, projectID, externalID string) (*models.PublicEndUser, error) {
	l, version, mem := remember(s.db, tableEndUsers)
	ext := endUserExtKey(projectID, externalID)
	if mem {
		if id, hit := l.endUsersByExt.Get(ext, version); hit {
			if u, hit := l.endUsers.Get(id, version); hit {
				return &u, nil
			}
		}
	}
	var u models.PublicEndUser
	err := s.db.WithContext(ctx).First(&u, "project_id = ? AND external_id = ?", projectID, externalID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if mem {
		l.endUsers.Put(u.ID, version, u)
		l.endUsersByExt.Put(ext, version, u.ID)
	}
	return &u, nil
}

// RenameEndUser moves an end user to a new external id (legacy guest ids).
func (s *Store) RenameEndUser(ctx context.Context, id, externalID string) error {
	return s.db.WithContext(ctx).Model(&models.PublicEndUser{}).Where("id = ?", id).Update("external_id", externalID).Error
}

// EnsureEndUser returns the project's end user for externalID, creating it on
// first sight. A disabled end user is returned with ErrDisabled. An id already
// held by another kind of user (an e-mail account, a guest) is refused: one way
// in can never take over an account made another way.
func (s *Store) EnsureEndUser(ctx context.Context, projectID, externalID, kind, email string) (*models.PublicEndUser, error) {
	externalID = strings.TrimSpace(externalID)
	email = strings.TrimSpace(email)
	if projectID == "" || !ValidExternalID(externalID) && !(kind == UserManaged && len(externalID) <= 200) ||
		!validEmail(email) || (kind != UserManaged && kind != UserToken && kind != UserGuest) {
		return nil, ErrBadInput
	}
	now := time.Now()
	var u models.PublicEndUser
	err := s.db.WithContext(ctx).First(&u, "project_id = ? AND external_id = ?", projectID, externalID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		var p models.PublicProject
		if err := s.db.WithContext(ctx).Select("id").First(&p, "id = ?", projectID).Error; err != nil {
			return nil, ErrNotFound
		}
		u = models.PublicEndUser{
			ID: strings.ReplaceAll(uuid.NewString(), "-", ""), ProjectID: projectID, ExternalID: externalID,
			Kind: kind, Email: email, CreatedAt: now, LastSeenAt: &now,
		}
		// Read before the insert: a change to the row after it moves the version,
		// so the copy kept here is never served stale.
		l, version, mem := remember(s.db, tableEndUsers)
		if err := s.db.WithContext(ctx).Create(&u).Error; err != nil {
			// Two first requests of the same user at once: the other one created it, and it is this user too.
			var made models.PublicEndUser
			if s.db.WithContext(ctx).First(&made, "project_id = ? AND external_id = ?", projectID, externalID).Error != nil {
				return nil, err
			}
			u = made
			if u.Kind != kind {
				return nil, ErrBadInput
			}
			if u.Disabled {
				return &u, ErrDisabled
			}
			return &u, nil
		}
		if mem {
			l.endUsers.Put(u.ID, version, u)
			l.endUsersByExt.Put(endUserExtKey(projectID, externalID), version, u.ID)
		}
		return &u, nil
	}
	if err != nil {
		return nil, err
	}
	if u.Kind != kind {
		return nil, ErrBadInput
	}
	if u.Disabled {
		return &u, ErrDisabled
	}
	_ = s.db.WithContext(ctx).Model(&models.PublicEndUser{}).Where("id = ?", u.ID).Update("last_seen_at", now)
	return &u, nil
}

func (s *Store) ListEndUsers(ctx context.Context, ownerScope, projectID string) ([]models.PublicEndUser, error) {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return nil, err
	}
	var out []models.PublicEndUser
	err := s.db.WithContext(ctx).Where("project_id = ?", projectID).Order("created_at").Find(&out).Error
	return out, err
}

// PageEndUsers lists a project's end users oldest first, limit at a time, after
// the user the cursor names. It also says whether more follow.
func (s *Store) PageEndUsers(ctx context.Context, projectID, cursor string, limit int) ([]models.PublicEndUser, bool, error) {
	q := s.db.WithContext(ctx).Where("project_id = ?", projectID)
	if cursor != "" {
		var at models.PublicEndUser
		if err := s.db.WithContext(ctx).Select("id", "created_at").First(&at, "project_id = ? AND id = ?", projectID, cursor).Error; err != nil {
			return nil, false, ErrBadInput
		}
		q = q.Where("created_at > ? OR (created_at = ? AND id > ?)", at.CreatedAt, at.CreatedAt, at.ID)
	}
	var out []models.PublicEndUser
	if err := q.Order("created_at, id").Limit(limit + 1).Find(&out).Error; err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// SetEndUserProfile changes the e-mail and/or the name a creator keeps for one
// of its users; nil leaves a field as it is.
func (s *Store) SetEndUserProfile(ctx context.Context, projectID, endUserID string, email, name *string) error {
	set := map[string]any{}
	if email != nil {
		e := strings.TrimSpace(*email)
		if !validEmail(e) {
			return ErrBadInput
		}
		set["email"] = e
	}
	if name != nil {
		n := strings.TrimSpace(*name)
		if len(n) > 200 || strings.ContainsFunc(n, unicode.IsControl) {
			return ErrBadInput
		}
		set["name"] = n
	}
	if len(set) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Model(&models.PublicEndUser{}).Where("id = ? AND project_id = ?", endUserID, projectID).Updates(set).Error
}

// BillEndUserTo counts what an end user uses from now on as another's of the same project.
func (s *Store) BillEndUserTo(ctx context.Context, u *models.PublicEndUser, payer *models.PublicEndUser) error {
	if payer.ProjectID != u.ProjectID || payer.ID == u.ID {
		return ErrBadInput
	}
	if u.BilledTo == payer.ID {
		return nil
	}
	if err := s.db.WithContext(ctx).Model(&models.PublicEndUser{}).Where("id = ?", u.ID).Update("billed_to", payer.ID).Error; err != nil {
		return err
	}
	u.BilledTo = payer.ID
	return nil
}

// EndTokens ends at once every token already given to the end user; they sign
// in again (or the creator's server mints a new token).
func (s *Store) EndTokens(ctx context.Context, ownerScope, projectID, endUserID string) error {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return err
	}
	res := s.db.WithContext(ctx).Model(&models.PublicEndUser{}).
		Where("id = ? AND project_id = ?", endUserID, projectID).Update("token_gen", gorm.Expr("token_gen + 1"))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return s.revokeSessions(ctx, endUserID)
}

func (s *Store) revokeSessions(ctx context.Context, endUserID string) error {
	return s.db.WithContext(ctx).Model(&models.PublicEndUserSession{}).
		Where("end_user_id = ? AND revoked_at IS NULL", endUserID).Update("revoked_at", time.Now()).Error
}

// DeleteEndUser removes one of the project's users with its sign-in sessions,
// codes and counters. Its tokens stop working at once (they name a row that no
// longer exists); the same site id coming back later is a new user.
func (s *Store) DeleteEndUser(ctx context.Context, ownerScope, projectID, endUserID string) error {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id = ? AND project_id = ?", endUserID, projectID).Delete(&models.PublicEndUser{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		for _, m := range []any{&models.PublicEndUserSession{}, &models.PublicSignInCode{}, &models.PublicUsage{}} {
			if err := tx.Where("end_user_id = ?", endUserID).Delete(m).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SetEndUserDisabled(ctx context.Context, ownerScope, projectID, endUserID string, disabled bool) error {
	if _, err := s.GetProject(ctx, ownerScope, projectID); err != nil {
		return err
	}
	res := s.db.WithContext(ctx).Model(&models.PublicEndUser{}).
		Where("id = ? AND project_id = ?", endUserID, projectID).
		Updates(map[string]any{"disabled": disabled, "token_gen": gorm.Expr("token_gen + 1")})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	if disabled {
		return s.revokeSessions(ctx, endUserID)
	}
	return nil
}

// Whose accounts the agent uses when it calls a connector (Gmail, Calendar…)
// for an end user of the project.
const (
	// ConnectorsOwner: the creator's own connected accounts, for everyone
	// (an agent sending from its business's mailbox). Only when the creator
	// chose it: every visitor then acts through those accounts.
	ConnectorsOwner = "owner"
	// ConnectorsVisitor: each end user connects and uses their OWN accounts
	// (an assistant that reads the visitor's calendar). The creator still
	// decides which connectors the agent may use. The default.
	ConnectorsVisitor = "visitor"
)

// Settings are the project rules a creator sets. Unknown keys are kept as-is.
type Settings struct {
	Guests     bool          `json:"guests"`
	Connectors string        `json:"connectors,omitempty"`
	Quota      QuotaSettings `json:"quota,omitempty"`
}

// QuotaSettings: the project's own calendar and its ceilings for all its end
// users together (a bot or a sudden rush never drains the balance).
type QuotaSettings struct {
	Timezone      string  `json:"timezone,omitempty"`
	ProjectLimits []Limit `json:"project_limits,omitempty"`
}

func SettingsOf(p *models.PublicProject) Settings {
	var s Settings
	_ = json.Unmarshal([]byte(p.Settings), &s)
	if s.Connectors != ConnectorsOwner {
		s.Connectors = ConnectorsVisitor
	}
	return s
}

// validSettings rejects a value a rule cannot take (the raw JSON is stored as is).
func validSettings(raw json.RawMessage) bool {
	var s struct {
		Connectors *string        `json:"connectors"`
		Quota      *QuotaSettings `json:"quota"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return false
	}
	if s.Quota != nil {
		if s.Quota.Timezone != "" {
			if _, err := time.LoadLocation(s.Quota.Timezone); err != nil {
				return false
			}
		}
		if validLimits(s.Quota.ProjectLimits) != nil {
			return false
		}
	}
	return s.Connectors == nil || *s.Connectors == ConnectorsOwner || *s.Connectors == ConnectorsVisitor
}

// AllowsOrigin reports whether a browser origin may call the project.
func AllowsOrigin(p *models.PublicProject, origin string) bool {
	n, err := NormalizeOrigin(origin)
	if err != nil {
		return false
	}
	for _, o := range decodeList(p.Origins) {
		if o == n {
			return true
		}
	}
	return false
}

// Exposes reports whether the project lets its end users reach appID.
func Exposes(p *models.PublicProject, appID string) bool {
	for _, a := range decodeList(p.Agents) {
		if a == appID {
			return true
		}
	}
	return false
}

func isAllowedOriginScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "http", "https", "tauri", "capacitor", "app":
		return true
	default:
		return false
	}
}

func NormalizeOrigin(o string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(o))
	if err != nil || !isAllowedOriginScheme(u.Scheme) || u.Host == "" || strings.Contains(u.Host, "*") {
		return "", ErrBadInput
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return "", ErrBadInput
	}
	return strings.ToLower(u.Scheme + "://" + u.Host), nil
}

func hashKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func cleanList(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func decodeList(s string) []string {
	var out []string
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// OriginsOf lists the sites a project allows (its published app among them).
func OriginsOf(p *models.PublicProject) []string { return decodeList(p.Origins) }

// OperatorScope owns the projects made on the runtime's own machine (the
// `tided key create` command): the person who runs the runtime, not an
// account of it.
const OperatorScope = "operator"

func (s *Store) CreateOperatorKey(ctx context.Context, agents []string, name string) (string, error) {
	return s.CreateOperatorKeyWithOrigins(ctx, agents, name, nil)
}

func (s *Store) CreateOperatorKeyWithOrigins(ctx context.Context, agents []string, name string, origins []string) (string, error) {
	agents = cleanList(agents)
	if len(agents) == 0 {
		return "", ErrBadInput
	}
	if strings.TrimSpace(name) == "" {
		name = strings.Join(agents, ", ")
	}
	p, err := s.CreateProject(ctx, OperatorScope, OperatorScope, name)
	if err != nil {
		return "", err
	}
	enabled := true
	patch := ProjectPatch{Enabled: &enabled, Agents: &agents}
	if cleanedOrigins := cleanList(origins); len(cleanedOrigins) > 0 {
		validOrigins := make([]string, 0, len(cleanedOrigins))
		for _, o := range cleanedOrigins {
			if norm, err := NormalizeOrigin(o); err == nil {
				validOrigins = append(validOrigins, norm)
			}
		}
		if len(validOrigins) > 0 {
			patch.Origins = &validOrigins
		}
	}
	if _, err := s.UpdateProject(ctx, OperatorScope, p.ID, patch); err != nil {
		return "", err
	}
	raw, _, err := s.CreateKey(ctx, OperatorScope, p.ID, KeySecret)
	return raw, err
}
