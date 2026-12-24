package usersnippets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

var ErrNotFound = errors.New("usersnippets: snippet not found")

var ErrInvalidInput = errors.New("usersnippets: invalid input")

type Snippet struct {
	ID        string    `json:"id"`
	AppID     string    `json:"app_id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Emoji     string    `json:"emoji,omitempty"`
	Tags      []string  `json:"tags,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Store struct{ db *gorm.DB }

func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

func toSnippet(r models.UserSnippet) Snippet {
	return Snippet{
		ID:        r.ID,
		AppID:     r.AppID,
		Title:     r.Title,
		Body:      r.Body,
		Emoji:     r.Emoji,
		Tags:      r.Tags,
		CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt,
	}
}

func (s *Store) List(ctx context.Context, userID, appID string) ([]Snippet, error) {
	var rows []models.UserSnippet
	if err := s.db.WithContext(ctx).
		Where("user_id = ? AND app_id = ?", userID, appID).
		Order("updated_at DESC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Snippet, len(rows))
	for i := range rows {
		out[i] = toSnippet(rows[i])
	}
	return out, nil
}

func (s *Store) Create(ctx context.Context, userID, appID, title, body, emoji string, tags []string) (Snippet, error) {
	return s.CreateWithID(ctx, uuid.NewString(), userID, appID, title, body, emoji, tags)
}

const (
	MaxTitleChars = 200
	MaxEmojiChars = 16
)

func checkSizes(title, emoji string) error {
	if utf8.RuneCountInString(title) > MaxTitleChars {
		return fmt.Errorf("%w: title takes at most %d characters", ErrInvalidInput, MaxTitleChars)
	}
	if utf8.RuneCountInString(emoji) > MaxEmojiChars {
		return fmt.Errorf("%w: emoji takes at most %d characters", ErrInvalidInput, MaxEmojiChars)
	}
	return nil
}

func NamedID(userID, appID, name string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("tide.snippet\x00"+userID+"\x00"+appID+"\x00"+name)).String()
}

func (s *Store) CreateWithID(ctx context.Context, id, userID, appID, title, body, emoji string, tags []string) (Snippet, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Snippet{}, fmt.Errorf("%w: title required", ErrInvalidInput)
	}
	if strings.TrimSpace(body) == "" {
		return Snippet{}, fmt.Errorf("%w: body required", ErrInvalidInput)
	}
	if err := checkSizes(title, strings.TrimSpace(emoji)); err != nil {
		return Snippet{}, err
	}
	now := time.Now().UTC()
	row := models.UserSnippet{
		ID:        id,
		UserID:    userID,
		AppID:     appID,
		Title:     title,
		Body:      body,
		Emoji:     strings.TrimSpace(emoji),
		Tags:      tags,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return Snippet{}, err
	}
	return toSnippet(row), nil
}

func (s *Store) Update(ctx context.Context, userID, appID, id string, title, body, emoji *string, tags *[]string) (Snippet, error) {
	var row models.UserSnippet
	err := s.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND app_id = ?", id, userID, appID).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Snippet{}, ErrNotFound
	}
	if err != nil {
		return Snippet{}, err
	}

	if title != nil {
		t := strings.TrimSpace(*title)
		if t == "" {
			return Snippet{}, fmt.Errorf("%w: title cannot be empty", ErrInvalidInput)
		}
		row.Title = t
	}
	if body != nil {
		if strings.TrimSpace(*body) == "" {
			return Snippet{}, fmt.Errorf("%w: body cannot be empty", ErrInvalidInput)
		}
		row.Body = *body
	}
	if emoji != nil {
		row.Emoji = strings.TrimSpace(*emoji)
	}
	if tags != nil {
		row.Tags = *tags
	}
	if err := checkSizes(row.Title, row.Emoji); err != nil {
		return Snippet{}, err
	}
	row.UpdatedAt = time.Now().UTC()
	if err := s.db.WithContext(ctx).Save(&row).Error; err != nil {
		return Snippet{}, err
	}
	return toSnippet(row), nil
}

func (s *Store) Delete(ctx context.Context, userID, appID, id string) error {
	res := s.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND app_id = ?", id, userID, appID).
		Delete(&models.UserSnippet{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}
