package userskills

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func openDB(t *testing.T) (*gorm.DB, *atomic.Int64) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "skills.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.UserSkill{}); err != nil {
		t.Fatal(err)
	}
	raw, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	reads := &atomic.Int64{}
	if err := db.Callback().Query().Before("gorm:query").Register("count_reads", func(*gorm.DB) { reads.Add(1) }); err != nil {
		t.Fatal(err)
	}
	return db, reads
}

func names(list []Summary) string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.Name
	}
	return strings.Join(out, ",")
}

func TestStore_KnowingTheSkillsNeverReadsTheDatabase(t *testing.T) {
	ctx := context.Background()
	db, reads := openDB(t)
	first := NewStore(db)
	for _, sk := range [][3]string{{"ada", "titles", "the titles"}, {"ada", "letters", "the letters"}, {"bob", "titles", "other titles"}} {
		if _, _, err := first.Put(ctx, sk[0], "desk", sk[1], "When writing "+sk[2], "Body of "+sk[2]); err != nil {
			t.Fatal(err)
		}
	}

	s, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	reads.Store(0)
	for range 100 {
		if got := names(s.Summaries("ada", "desk")); got != "letters,titles" {
			t.Fatalf("ada's skills after a restart = %q", got)
		}
		if s.Summaries("ada", "other-app") != nil || s.Summaries("eve", "desk") != nil {
			t.Fatal("a skill was shown outside its user and app")
		}
		if _, found, err := s.GetByName(ctx, "eve", "desk", "/titles"); found || err != nil {
			t.Fatalf("eve loaded a skill that is not hers (found=%v err=%v)", found, err)
		}
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("%d database reads to know the skills, want 0", n)
	}
	for range 100 {
		sk, found, err := s.GetByName(ctx, "bob", "desk", "/Titles")
		if err != nil || !found || sk.Instructions != "Body of other titles" {
			t.Fatalf("bob's skill = %+v found=%v err=%v", sk, found, err)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d database reads for 100 loads of one skill, want 1", n)
	}
}

func TestStore_AChangeIsSeenAtOnce(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t)
	s := NewStore(db)
	body := func() string {
		t.Helper()
		sk, _, err := s.GetByName(ctx, "ada", "desk", "titles")
		if err != nil {
			t.Fatal(err)
		}
		return sk.Instructions
	}
	if _, created, err := s.Put(ctx, "ada", "desk", "titles", "one", "first"); err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if body() != "first" {
		t.Fatal("the skill was not saved")
	}
	before := s.Summaries("ada", "desk")[0].UpdatedAt
	if _, created, err := s.Put(ctx, "ada", "desk", "titles", "two", "second"); err != nil || created {
		t.Fatalf("replacing: created=%v err=%v", created, err)
	}
	sum := s.Summaries("ada", "desk")
	if body() != "second" || len(sum) != 1 || sum[0].Description != "two" || !sum[0].UpdatedAt.After(before) {
		t.Fatalf("after the change: body=%q list=%+v", body(), sum)
	}
	if err := s.DeleteByName(ctx, "ada", "desk", "titles"); err != nil {
		t.Fatal(err)
	}
	if body() != "" || s.Summaries("ada", "desk") != nil {
		t.Fatal("a deleted skill is still there")
	}
	if err := s.DeleteByName(ctx, "ada", "desk", "titles"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting twice = %v", err)
	}
}

func TestStore_DeletingAUserLeavesNoSkill(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t)
	s := NewStore(db)
	for _, o := range [][2]string{{"ada", "desk"}, {"ada", "shop"}, {"bob", "desk"}} {
		if _, _, err := s.Put(ctx, o[0], o[1], "titles", "d", "b"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteUser(ctx, "ada"); err != nil {
		t.Fatal(err)
	}
	var left []models.UserSkill
	db.Find(&left)
	if len(left) != 1 || left[0].UserID != "bob" || s.Summaries("ada", "desk") != nil || s.Summaries("ada", "shop") != nil || s.Summaries("bob", "desk") == nil {
		t.Fatalf("left in the database: %+v", left)
	}
}

func TestStore_RefusesWhatTheDatabaseWouldCut(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t)
	s := NewStore(db)
	if _, _, err := s.Put(ctx, "ada", "desk", "titles", strings.Repeat("é", MaxDescription+1), "b"); !errors.Is(err, ErrDescription) {
		t.Fatalf("a description too long = %v", err)
	}
	sk, _, err := s.Put(ctx, "ada", "desk", "titles", strings.Repeat("é", MaxDescription), "b")
	if err != nil || len([]rune(sk.Description)) != MaxDescription {
		t.Fatalf("the longest description = %v", err)
	}
	if sk, _, err = s.Put(ctx, "ada", "desk", "titles", "one\n# line", "b"); err != nil || sk.Description != "one # line" {
		t.Fatalf("a description on two lines = %q %v", sk.Description, err)
	}
	if _, _, err := s.Put(ctx, "ada", "desk", "titles", "d", " "); !errors.Is(err, ErrInstructions) {
		t.Fatalf("no instructions = %v", err)
	}
}

func TestStore_ReadersAndWritersTogether(t *testing.T) {
	ctx := context.Background()
	db, _ := openDB(t)
	s := NewStore(db)
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range 25 {
				text := strings.Repeat("x", w*25+i+1)
				if _, _, err := s.Put(ctx, "ada", "desk", "titles", text, text); err != nil && !errors.Is(err, ErrNameConflict) {
					t.Error(err)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				s.Summaries("ada", "desk")
				if _, _, err := s.GetByName(ctx, "ada", "desk", "titles"); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	var row models.UserSkill
	if err := db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	sk, _, _ := s.GetByName(ctx, "ada", "desk", "titles")
	if got := s.Summaries("ada", "desk"); len(got) != 1 || got[0].Description != row.Description || sk.Instructions != row.Instructions {
		t.Fatal("memory and the database do not agree")
	}
}

func TestBodyCache_StaysWithinItsSize(t *testing.T) {
	var c bodyCache
	big := Skill{Instructions: strings.Repeat("x", bodyCacheBytes/4)}
	for rev := range uint64(50) {
		c.put(rev, big)
	}
	if n := len(c.young) + len(c.old); n > 8 {
		t.Fatalf("%d large skills kept", n)
	}
	if _, ok := c.get(49); !ok {
		t.Fatal("the last skill loaded was forgotten")
	}
}
