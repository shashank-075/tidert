package sessionstore

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// MetaIndex knows which session folders belong to which user, so that listing
// one user's sessions never reads everyone's. It is built by one walk of the
// folder, then kept by the writes that go through WriteMetaAtomic.
type MetaIndex struct {
	root string
	once sync.Once

	mu     sync.Mutex
	byUser map[string]map[string]struct{}
	userOf map[string]string
}

var metaIndexes sync.Map // root -> *MetaIndex

// MetaIndexOf returns the index of a sessions folder.
func MetaIndexOf(root string) *MetaIndex {
	root = filepath.Clean(root)
	v, _ := metaIndexes.LoadOrStore(root, &MetaIndex{
		root: root, byUser: map[string]map[string]struct{}{}, userOf: map[string]string{},
	})
	return v.(*MetaIndex)
}

// noteMeta records a session that was just written.
func noteMeta(dir string, m *Meta) {
	dir = filepath.Clean(dir)
	metaIndexes.Range(func(root, v any) bool {
		if strings.HasPrefix(dir, root.(string)+string(filepath.Separator)) {
			v.(*MetaIndex).note(dir, m.UserID)
		}
		return true
	})
}

func (x *MetaIndex) note(dir, user string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if old, known := x.userOf[dir]; known {
		if old == user {
			return
		}
		delete(x.byUser[old], dir)
	}
	if x.byUser[user] == nil {
		x.byUser[user] = map[string]struct{}{}
	}
	x.byUser[user][dir] = struct{}{}
	x.userOf[dir] = user
}

func (x *MetaIndex) forget(dir string) {
	forgetCachedMeta(dir)
	x.mu.Lock()
	defer x.mu.Unlock()
	user := x.userOf[dir]
	delete(x.byUser[user], dir)
	if len(x.byUser[user]) == 0 {
		delete(x.byUser, user)
	}
	delete(x.userOf, dir)
}

func (x *MetaIndex) build() {
	_ = filepath.WalkDir(x.root, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || e.Name() != metaFilename {
			return nil
		}
		dir := filepath.Dir(path)
		if _, _, isSub := SubAgentSession(DecodeSessionDir(filepath.Base(dir))); isSub {
			return nil
		}
		if m, err := ReadMetaCached(path); err == nil && m != nil {
			x.mu.Lock()
			_, known := x.userOf[dir]
			x.mu.Unlock()
			if !known {
				x.note(dir, m.UserID)
			}
		}
		return nil
	})
}

// Files returns the meta files of a user's sessions and of those without a
// user; every session when user is "".
func (x *MetaIndex) Files(user string) []string {
	x.once.Do(x.build)
	x.mu.Lock()
	dirs := make([]string, 0, len(x.byUser[user])+len(x.byUser[""]))
	if user == "" {
		for dir := range x.userOf {
			dirs = append(dirs, dir)
		}
	} else {
		for _, set := range []map[string]struct{}{x.byUser[user], x.byUser[""]} {
			for dir := range set {
				dirs = append(dirs, dir)
			}
		}
	}
	x.mu.Unlock()
	files := dirs[:0]
	for _, dir := range dirs {
		file := filepath.Join(dir, metaFilename)
		if _, err := os.Stat(file); err != nil {
			x.forget(dir)
			continue
		}
		files = append(files, file)
	}
	return files
}
