package toolselecteval

// Slot is one requested run of one question in one variant.
type Slot struct {
	Variant  string
	Question Question
	Run      int
	Record   *Record // nil means not completed
}

// Result covers every run the invocation asked for, ordered by
// variant, then question, then run.
type Result struct {
	Slots []Slot
}

// Incomplete returns the number of requested runs that did not complete.
func (r Result) Incomplete() int {
	n := 0
	for _, s := range r.Slots {
		if s.Record == nil {
			n++
		}
	}
	return n
}
