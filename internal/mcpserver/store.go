package mcpserver

import "mrinspect/internal/reviewer"

// storeCapacity is how many review results the store keeps (REQ-04).
const storeCapacity = 32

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
type reviewStore struct{}

func newReviewStore() *reviewStore { return &reviewStore{} }

// Put stores r and returns its new review id.
func (st *reviewStore) Put(r storedReview) string { return "" }

// Get returns the review stored under id.
func (st *reviewStore) Get(id string) (storedReview, bool) { return storedReview{}, false }

// Len is the number of reviews currently held.
func (st *reviewStore) Len() int { return 0 }
