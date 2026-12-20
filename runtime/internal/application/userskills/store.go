package userskills

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

var (
	ErrNotFound     = errors.New("userskills: skill not found")
	ErrNameConflict = errors.New("userskills: a skill with this name already exists")
	ErrInvalidName  = errors.New("userskills: invalid skill name")
	ErrDescription  = errors.New("userskills: a description has at most 300 characters")
	ErrInstructions = errors.New("userskills: instructions required")
)

// MaxDescription is the width of the description column, in characters.
const MaxDescription = 300

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func NormalizeName(name string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	if !nameRE.MatchString(n) {
		return "", ErrInvalidName
	}
	return n, nil
}

type Skill struct {
	ID           string    `json:"id"`
	UserID       string    `json:"user_id"`
	AppID        string    `json:"app_id"`
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	Instructions string    `json:"instructions"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Summary is what an agent is told about a skill before it loads it.
type Summary struct {
	Name        string
	Description string
	UpdatedAt   time.Time
}

type owner struct{ user, app string }

type indexed struct {
	Summary
	id  string
	rev uint64
}

// Store keeps every user's skills in the database and their names and
// descriptions in memory, so that telling an agent which skills exist never
// reads the database. Open loads the index; each write updates it.
type Store struct {
	db *gorm.DB

	// writes orders the database writes and the index updates that follow them.
	writes sync.Mutex

	mu     sync.RWMutex
	index  map[owner][]indexed
	rev    uint64
	bodies bodyCache
}

// Open returns a store whose index holds every skill of the database.
func Open(ctx context.Context, db *gorm.DB) (*Store, error) {
	s := NewStore(db)
	var rows []models.UserSkill
	err := db.WithContext(ctx).Omit("instructions").FindInBatches(&rows, 2000, func(*gorm.DB, int) error {
		for _, r := range rows {
			s.put(r)
		}
		return nil
	}).Error
	if err != nil {
		return nil, err
	}
	return s, nil
}

// NewStore returns a store for an empty database; Open is for one that may hold skills.
func NewStore(db *gorm.DB) *Store {
	return &Store{db: db, index: map[owner][]indexed{}}
}

// Summaries lists the user's skills by name, from memory.
func (s *Store) Summaries(userID, appID string) []Summary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.index[owner{userID, appID}]
	if len(list) == 0 {
		return nil
	}
	out := make([]Summary, len(list))
	for i := range list {
		out[i] = list[i].Summary
	}
	return out
}

func (s *Store) put(r models.UserSkill) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rev++
	key := owner{r.UserID, r.AppID}
	list := make([]indexed, 0, len(s.index[key])+1)
	for _, e := range s.index[key] {
		if e.id != r.ID {
			list = append(list, e)
		}
	}
	list = append(list, indexed{Summary{r.Name, r.Description, r.UpdatedAt}, r.ID, s.rev})
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	s.index[key] = list
}

func (s *Store) drop(userID, appID, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := owner{userID, appID}
	var list []indexed
	for _, e := range s.index[key] {
		if e.id != id {
			list = append(list, e)
		}
	}
	if len(list) == 0 {
		delete(s.index, key)
		return
	}
	s.index[key] = list
}

func (s *Store) find(userID, appID, name string) (indexed, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.index[owner{userID, appID}] {
		if e.Name == name {
			return e, true
		}
	}
	return indexed{}, false
}

// DeleteUser removes every skill of a user, in every app.
func (s *Store) DeleteUser(ctx context.Context, userID string) error {
	s.writes.Lock()
	defer s.writes.Unlock()
	if err := s.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&models.UserSkill{}).Error; err != nil {
		return err
	}
	s.forget(func(o owner) bool { return o.user == userID })
	return nil
}

// ForgetApp drops an uninstalled app from the index; uninstalling it deleted its rows.
func (s *Store) ForgetApp(appID string) {
	s.writes.Lock()
	defer s.writes.Unlock()
	s.forget(func(o owner) bool { return o.app == appID })
}

func (s *Store) forget(match func(owner) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for o := range s.index {
		if match(o) {
			delete(s.index, o)
		}
	}
}

func toSkill(r models.UserSkill) Skill {
	return Skill{
		ID:           r.ID,
		UserID:       r.UserID,
		AppID:        r.AppID,
		Name:         r.Name,
		Description:  r.Description,
		Instructions: r.Instructions,
		CreatedAt:    r.CreatedAt,
		UpdatedAt:    r.UpdatedAt,
	}
}

func (s *Store) List(ctx context.Context, userID, appID string) ([]Skill, error) {
	var rows []models.UserSkill
	if err := s.db.WithContext(ctx).
		Where("user_id = ? AND app_id = ?", userID, appID).
		Order("updated_at DESC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Skill, len(rows))
	for i := range rows {
		out[i] = toSkill(rows[i])
	}
	return out, nil
}

// GetByName returns a skill with its instructions. A name the user does not
// have is answered from memory, and instructions are read once per version.
func (s *Store) GetByName(ctx context.Context, userID, appID, name string) (Skill, bool, error) {
	n := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "/")))
	e, ok := s.find(userID, appID, n)
	if !ok {
		return Skill{}, false, nil
	}
	if sk, ok := s.bodies.get(e.rev); ok {
		return sk, true, nil
	}
	var row models.UserSkill
	err := s.db.WithContext(ctx).Where("id = ? AND user_id = ? AND app_id = ?", e.id, userID, appID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Skill{}, false, nil
	}
	if err != nil {
		return Skill{}, false, err
	}
	sk := toSkill(row)
	// Kept under the version the index named before the read: if the skill changed
	// meanwhile, that version is never asked for again.
	s.bodies.put(e.rev, sk)
	return sk, true, nil
}

// Put creates the skill or replaces the one that has this name.
func (s *Store) Put(ctx context.Context, userID, appID, name, description, instructions string) (Skill, bool, error) {
	n, err := NormalizeName(name)
	if err != nil {
		return Skill{}, false, err
	}
	if e, ok := s.find(userID, appID, n); ok {
		sk, err := s.Update(ctx, userID, appID, e.id, nil, &description, &instructions)
		if !errors.Is(err, ErrNotFound) {
			return sk, false, err
		}
	}
	sk, err := s.Create(ctx, userID, appID, n, description, instructions)
	return sk, err == nil, err
}

// DeleteByName removes the user's skill that has this name.
func (s *Store) DeleteByName(ctx context.Context, userID, appID, name string) error {
	e, ok := s.find(userID, appID, strings.ToLower(strings.TrimSpace(name)))
	if !ok {
		return ErrNotFound
	}
	return s.Delete(ctx, userID, appID, e.id)
}

func checkDescription(d string) (string, error) {
	d = strings.Join(strings.Fields(d), " ")
	if utf8.RuneCountInString(d) > MaxDescription {
		return "", ErrDescription
	}
	return d, nil
}

func (s *Store) Create(ctx context.Context, userID, appID, name, description, instructions string) (Skill, error) {
	n, err := NormalizeName(name)
	if err != nil {
		return Skill{}, err
	}
	if strings.TrimSpace(instructions) == "" {
		return Skill{}, ErrInstructions
	}
	description, err = checkDescription(description)
	if err != nil {
		return Skill{}, err
	}

	s.writes.Lock()
	defer s.writes.Unlock()
	taken, err := s.nameTaken(ctx, userID, appID, n, "")
	if err != nil {
		return Skill{}, err
	}
	if taken {
		return Skill{}, ErrNameConflict
	}

	now := time.Now().UTC()
	row := models.UserSkill{
		ID:           uuid.NewString(),
		UserID:       userID,
		AppID:        appID,
		Name:         n,
		Description:  description,
		Instructions: instructions,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return Skill{}, err
	}
	s.put(row)
	return toSkill(row), nil
}

func (s *Store) Update(ctx context.Context, userID, appID, id string, name, description, instructions *string) (Skill, error) {
	s.writes.Lock()
	defer s.writes.Unlock()
	var row models.UserSkill
	err := s.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND app_id = ?", id, userID, appID).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Skill{}, ErrNotFound
	}
	if err != nil {
		return Skill{}, err
	}

	if name != nil {
		n, err := NormalizeName(*name)
		if err != nil {
			return Skill{}, err
		}
		if n != row.Name {
			taken, err := s.nameTaken(ctx, userID, appID, n, row.ID)
			if err != nil {
				return Skill{}, err
			}
			if taken {
				return Skill{}, ErrNameConflict
			}
			row.Name = n
		}
	}
	if description != nil {
		if row.Description, err = checkDescription(*description); err != nil {
			return Skill{}, err
		}
	}
	if instructions != nil {
		if strings.TrimSpace(*instructions) == "" {
			return Skill{}, ErrInstructions
		}
		row.Instructions = *instructions
	}
	row.UpdatedAt = time.Now().UTC()
	if err := s.db.WithContext(ctx).Save(&row).Error; err != nil {
		return Skill{}, err
	}
	s.put(row)
	return toSkill(row), nil
}

func (s *Store) Delete(ctx context.Context, userID, appID, id string) error {
	s.writes.Lock()
	defer s.writes.Unlock()
	res := s.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND app_id = ?", id, userID, appID).
		Delete(&models.UserSkill{})
	if res.Error != nil {
		return res.Error
	}
	s.drop(userID, appID, id)
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) nameTaken(ctx context.Context, userID, appID, name, excludeID string) (bool, error) {
	q := s.db.WithContext(ctx).Model(&models.UserSkill{}).
		Where("user_id = ? AND app_id = ? AND name = ?", userID, appID, name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	var count int64
	if err := q.Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}
