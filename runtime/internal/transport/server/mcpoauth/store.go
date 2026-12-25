package mcpoauth

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/versioned"
)

type Token struct {
	AccessToken  string            `json:"access_token"`
	RefreshToken string            `json:"refresh_token,omitempty"`
	TokenType    string            `json:"token_type,omitempty"`
	ExpiresAt    int64             `json:"expires_at,omitempty"`
	Scope        string            `json:"scope,omitempty"`
	Extra        map[string]string `json:"extra,omitempty"`
}

const (
	tableTokens  = "credentials"
	tableClients = "oauth_clients"
)

// WatchTables makes the tokens and clients kept in memory follow their changes on every instance. It comes before the
// database is opened.
func WatchTables() {
	db.WatchKeys(tableTokens, "user_id")
	db.WatchTables(tableClients)
}

type Store struct {
	db     *gorm.DB
	sealer *Sealer
	known  versioned.Table[Token]
}

func NewStore(conn *gorm.DB, sealer *Sealer) *Store {
	return &Store{db: conn, sealer: sealer}
}

func tokenKey(userID, provider string) string { return userID + "\x00" + provider }

// Get answers from memory while the user's tokens have not changed. A token that is not there is always looked for in
// the database.
func (s *Store) Get(ctx context.Context, userID, provider string) (*Token, error) {
	key, remember, version := tokenKey(userID, provider), db.VersionsTrusted(s.db), db.KeyVersion(tableTokens, userID)
	if remember {
		if tok, ok := s.known.Get(key, version); ok {
			return &tok, nil
		}
	}
	tok, _, err := s.read(ctx, userID, provider)
	if err == nil && tok != nil && remember {
		s.known.Put(key, version, *tok)
	}
	return tok, err
}

// read also returns the token as the database holds it, bytes that SQLite tells from the same text, for replace.
func (s *Store) read(ctx context.Context, userID, provider string) (*Token, []byte, error) {
	var row models.Credential
	err := s.db.WithContext(ctx).
		Where("user_id = ? AND provider = ?", userID, provider).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	plain, err := s.sealer.Open(string(row.Fields))
	if err != nil {
		return nil, nil, err
	}
	var tok Token
	if err := json.Unmarshal(plain, &tok); err != nil {
		return nil, nil, err
	}
	return &tok, row.Fields, nil
}

func (s *Store) seal(tok *Token) ([]byte, error) {
	plain, err := json.Marshal(tok)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealer.Seal(plain)
	return []byte(sealed), err
}

func (s *Store) Set(ctx context.Context, userID, provider string, tok *Token) error {
	sealed, err := s.seal(tok)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	row := models.Credential{
		ID:        uuid.New(),
		UserID:    userID,
		Provider:  provider,
		Fields:    sealed,
		CreatedAt: now,
		UpdatedAt: now,
	}
	return s.write(ctx, userID, func(tx *gorm.DB) error {
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "provider"}},
			DoUpdates: clause.AssignmentColumns([]string{"fields", "updated_at", "renewing_until"}),
		}).Create(&row).Error
	})
}

// replace writes tok only over the token that was read, and says whether it did.
func (s *Store) replace(ctx context.Context, userID, provider string, sealed []byte, tok *Token) (bool, error) {
	next, err := s.seal(tok)
	if err != nil {
		return false, err
	}
	var rows int64
	err = s.write(ctx, userID, func(tx *gorm.DB) error {
		res := tx.Model(&models.Credential{}).
			Where("user_id = ? AND provider = ? AND fields = ?", userID, provider, sealed).
			Updates(map[string]any{"fields": next, "updated_at": time.Now().UTC(), "renewing_until": 0})
		rows = res.RowsAffected
		return res.Error
	})
	return rows > 0, err
}

// claim makes this instance the only one to renew the token that was read, for as long as lease.
func (s *Store) claim(ctx context.Context, userID, provider string, sealed []byte, lease time.Duration) (bool, error) {
	now := time.Now()
	return s.setRenewing(ctx, userID, provider, now.Add(lease).Unix(), "fields = ? AND renewing_until <= ?", sealed, now.Unix())
}

// release lets another call renew the token at once after a renewal that failed.
func (s *Store) release(ctx context.Context, userID, provider string, sealed []byte) error {
	_, err := s.setRenewing(ctx, userID, provider, 0, "fields = ?", sealed)
	return err
}

func (s *Store) setRenewing(ctx context.Context, userID, provider string, until int64, cond string, args ...any) (bool, error) {
	var rows int64
	err := s.write(ctx, userID, func(tx *gorm.DB) error {
		res := tx.Model(&models.Credential{}).
			Where("user_id = ? AND provider = ?", userID, provider).Where(cond, args...).
			UpdateColumn("renewing_until", until)
		rows = res.RowsAffected
		return res.Error
	})
	return rows > 0, err
}

func (s *Store) write(ctx context.Context, userID string, write func(*gorm.DB) error) error {
	return db.WriteKey(s.db.WithContext(ctx), tableTokens, userID, write)
}

func (s *Store) Delete(ctx context.Context, userID, provider string) error {
	defer s.known.Drop(tokenKey(userID, provider))
	return s.write(ctx, userID, func(tx *gorm.DB) error {
		return tx.Where("user_id = ? AND provider = ?", userID, provider).Delete(&models.Credential{}).Error
	})
}
