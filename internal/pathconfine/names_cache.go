package pathconfine

import (
	"os"
	"sync"
	"time"
)

const (
	// nameCacheCapacity bounds how many directory listings are kept; the oldest
	// listing is dropped first.
	nameCacheCapacity = 256
	// nameCacheSettle is how long a directory must have been unchanged when it
	// was listed before the listing may be reused. Directory mod times have a
	// finite resolution, so a change made right after a listing could leave the
	// mod time as it was; a listing taken inside this window is never reused.
	nameCacheSettle = 200 * time.Millisecond
)

// listing is the set of names a directory held when it was read, with the
// directory identity the listing is valid for.
type listing struct {
	dir     string
	info    os.FileInfo
	names   map[string]struct{}
	trusted bool
}

var nameCache = struct {
	sync.Mutex
	byDir map[string]*listing
	order []string
}{byDir: make(map[string]*listing)}

// listedNames returns the names dir lists. A cached listing is reused only
// while the directory is the same one with the same mod time and size as when
// it was read, so a file created, renamed or removed later is always seen.
func listedNames(dir string) (map[string]struct{}, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	nameCache.Lock()
	cached := nameCache.byDir[dir]
	nameCache.Unlock()
	if cached != nil && cached.trusted && sameDirectory(cached.info, info) {
		return cached.names, nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		names[entry.Name()] = struct{}{}
	}
	// The directory is stat'ed before it is read; a change in between makes the
	// stored identity older than the listing, so the next call sees a mismatch.
	fresh := &listing{
		dir:     dir,
		info:    info,
		names:   names,
		trusted: time.Since(info.ModTime()) >= nameCacheSettle,
	}
	storeListing(fresh)
	return names, nil
}

func sameDirectory(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func storeListing(l *listing) {
	nameCache.Lock()
	defer nameCache.Unlock()
	if _, exists := nameCache.byDir[l.dir]; !exists {
		nameCache.order = append(nameCache.order, l.dir)
		if len(nameCache.order) > nameCacheCapacity {
			delete(nameCache.byDir, nameCache.order[0])
			nameCache.order = nameCache.order[1:]
		}
	}
	nameCache.byDir[l.dir] = l
}
