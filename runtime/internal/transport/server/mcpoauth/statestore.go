package mcpoauth

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

const stateTTL = 10 * time.Minute

type PendingState struct {
	State        string
	UserID       string
	AppID        string
	Provider     string
	ServerID     string
	Verifier     string
	Nonce        string
	RedirectURI  string
	ClientID     string
	ClientSecret string
	ReturnTo     string
}

type StateStore struct {
	db     *gorm.DB
	sealer *Sealer
}

func NewStateStore(db *gorm.DB, sealer *Sealer) *StateStore {
	return &StateStore{db: db, sealer: sealer}
}

func (s *StateStore) Put(ctx context.Context, p PendingState) error {
	sealedVerifier, err := s.sealer.Seal([]byte(p.Verifier))
	if err != nil {
		return err
	}
	sealedSecret, err := s.sealer.Seal([]byte(p.ClientSecret))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	row := models.OAuthState{
		State:        p.State,
		UserID:       p.UserID,
		AppID:        p.AppID,
		Provider:     p.Provider,
		ServerID:     p.ServerID,
		Verifier:     []byte(sealedVerifier),
		Nonce:        p.Nonce,
		RedirectURI:  p.RedirectURI,
		ClientID:     p.ClientID,
		ClientSecret: []byte(sealedSecret),
		ReturnTo:     p.ReturnTo,
		ExpiresAt:    now.Add(stateTTL),
		CreatedAt:    now,
	}
	return s.db.WithContext(ctx).Create(&row).Error
}

func (s *StateStore) TakeValid(ctx context.Context, state string) (*PendingState, error) {
	now := time.Now().UTC()
	s.db.WithContext(ctx).Where("expires_at < ?", now).Delete(&models.OAuthState{})

	var row models.OAuthState
	err := s.db.WithContext(ctx).Where("state = ?", state).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	del := s.db.WithContext(ctx).Where("state = ?", state).Delete(&models.OAuthState{})
	if del.Error != nil {
		return nil, del.Error
	}
	if del.RowsAffected == 0 {
		return nil, nil
	}
	if row.ExpiresAt.Before(now) {
		return nil, nil
	}
	verifier, err := s.sealer.Open(string(row.Verifier))
	if err != nil {
		return nil, err
	}
	var clientSecret []byte
	if len(row.ClientSecret) > 0 {
		if clientSecret, err = s.sealer.Open(string(row.ClientSecret)); err != nil {
			return nil, err
		}
	}
	return &PendingState{
		State:        row.State,
		UserID:       row.UserID,
		AppID:        row.AppID,
		Provider:     row.Provider,
		ServerID:     row.ServerID,
		Verifier:     string(verifier),
		Nonce:        row.Nonce,
		RedirectURI:  row.RedirectURI,
		ClientID:     row.ClientID,
		ClientSecret: string(clientSecret),
		ReturnTo:     row.ReturnTo,
	}, nil
}

func (s *StateStore) ReturnTo(ctx context.Context, state string) (returnTo string, found bool, err error) {
	var row models.OAuthState
	err = s.db.WithContext(ctx).Select("return_to", "expires_at").Where("state = ?", state).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if row.ExpiresAt.Before(time.Now().UTC()) {
		return "", false, nil
	}
	return row.ReturnTo, true, nil
}
