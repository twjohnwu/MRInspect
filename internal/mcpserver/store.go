package mcpserver

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sync"

	"mrinspect/internal/reviewer"
)

// storeCapacity is how many review results the store keeps (REQ-04).
const storeCapacity = 32

// reviewIDBytes is the number of random bytes in a review id.
const reviewIDBytes = 16

// storedReview is one successful review_mr result held in memory.
type storedReview struct {
	ProjectID  string
	MRIID      int
	HeadSHA    string
	Mode       string
	ReviewText string
	Findings   reviewer.FindingsResult
}

// reviewStore keeps the newest storeCapacity reviews, first in first out.
type reviewStore struct {
	mu      sync.Mutex
	order   []string // ids, oldest first
	reviews map[string]storedReview
}

func newReviewStore() *reviewStore {
	return &reviewStore{reviews: make(map[string]storedReview, storeCapacity)}
}

// Put stores r and returns its new review id. When the store is full the
// oldest review is dropped first.
func (st *reviewStore) Put(r storedReview) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	id := st.newID()
	for len(st.order) >= storeCapacity {
		delete(st.reviews, st.order[0])
		st.order = st.order[1:]
	}
	st.order = append(st.order, id)
	st.reviews[id] = r
	return id
}

// newID returns an unused id: 16 random bytes as 32 lowercase hex characters,
// so it cannot be derived from the project or MR. It panics when the system
// random source fails rather than fall back to a weak id; the handler wrapper
// turns that into internal_error. The caller holds st.mu.
func (st *reviewStore) newID() string {
	for {
		var b [reviewIDBytes]byte
		if _, err := rand.Read(b[:]); err != nil {
			panic("review id: system random source unavailable")
		}
		id := hex.EncodeToString(b[:])
		if _, taken := st.reviews[id]; !taken {
			return id
		}
	}
}

// Get returns the review stored under id.
func (st *reviewStore) Get(id string) (storedReview, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.reviews[id]
	return r, ok
}

// Len is the number of reviews currently held.
func (st *reviewStore) Len() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.order)
}

// Delete removes the review stored under id; an unknown id is a no-op.
func (st *reviewStore) Delete(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.reviews[id]; !ok {
		return
	}
	delete(st.reviews, id)
	if i := slices.Index(st.order, id); i >= 0 {
		st.order = slices.Delete(st.order, i, i+1)
	}
}

// reviewStorer is the store the server works against. reviewStore is the only
// production implementation; tests wrap it to end a call at a chosen point.
type reviewStorer interface {
	Put(r storedReview) string
	Get(id string) (storedReview, bool)
	Delete(id string)
	Len() int
}
