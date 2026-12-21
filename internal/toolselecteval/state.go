package toolselecteval

import "time"

// Record is one line of the state file: the raw response of one completed run.
type Record struct {
	Provider    string    `json:"provider"`
	Model       string    `json:"model"`
	RequestHash string    `json:"request_hash"`
	Run         int       `json:"run"`
	Variant     string    `json:"variant"`
	QuestionID  string    `json:"question_id"`
	Tool        string    `json:"tool"`      // name of the first call; empty when no call was made
	ArgsText    string    `json:"args_text"` // raw argument text, at most 8 KiB
	CallCount   int       `json:"call_count"`
	At          time.Time `json:"at"`
}
