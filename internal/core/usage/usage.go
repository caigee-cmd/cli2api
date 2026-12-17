// Package usage is the single metering entry point (D13 deliverable / R6).
package usage

// Record is one completion's token accounting.
type Record struct {
	Provider         string
	Model            string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Engine           string // legacy | v2
}

// Sink receives usage records. Dual-run during gray compares legacy vs v2.
type Sink interface {
	Record(Record)
}

// MemSink stores records for tests / dual-calc.
type MemSink struct {
	Items []Record
}

// Record appends.
func (m *MemSink) Record(r Record) {
	m.Items = append(m.Items, r)
}

// DiffTotal returns absolute total-token delta between two engines' last records.
func DiffTotal(a, b Record) int {
	d := a.TotalTokens - b.TotalTokens
	if d < 0 {
		return -d
	}
	return d
}
