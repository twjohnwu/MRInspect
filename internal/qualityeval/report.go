package qualityeval

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"

	"mrinspect/internal/evalfile"
)

// The conclusions a mode can get.
const (
	signalYes     = "yes"
	signalNone    = "none"
	signalUnknown = "unknown"
)

// signalNotes is the sentence printed under each conclusion.
var signalNotes = map[string]string{
	signalYes:     "配對題 recall 高於警報率。",
	signalNone:    "配對題 recall 不高於警報率：這個量測分不出有缺陷與沒缺陷的程式。",
	signalUnknown: "有未完成的次、配對題 recall 或警報率的分母是 0、沒有任何有行號的 finding，或對照題與它們指向的題裡有任何一次缺少結構化結果，無法判定。",
}

// The fixed words of the report.
const (
	reportTitle      = "# MCP 審查品質評測"
	modeHeading      = "## 模式："
	statusHeading    = "### 完成狀況"
	ratesHeading     = "### recall 與警報率"
	unmatchedHeading = "### 未對上的 finding"
	tableHeading     = "### 逐題表"
	signalHeading    = "### 訊號"

	labelTime       = "時間（UTC）"
	labelModes      = "模式"
	labelCases      = "題數"
	labelRuns       = "每題次數"
	templateNote    = "- 程式內建的 prompt 範本不在識別鍵內；改了範本之後要刪掉狀態檔才會重送。"
	signalPrefix    = "signal: "
	missingItem     = "- %s 第 %d 次：%s" // case id, run, reason
	completionLine  = "要求 %d 次，完成 %d 次，未完成 %d 次，沒有結構化結果 %d 次"
	tableColumns    = "| id | 種類 | 區域數 | 每一次對上的區域數 | 未對上的數量 |\n|---|---|---|---|---|"
	valueUnset      = "（未設定）"
	labelRecall     = "整體 recall"
	labelPaired     = "配對題 recall"
	labelAlarm      = "警報率"
	labelOther      = "其他"
	labelNoLine     = "沒有行號"
	incompleteMark  = "INCOMPLETE "
	cellIncomplete  = "-"
	cellUnstruct    = "none"
	rateNoChance    = "n/a"
	headerTimeShape = "2006-01-02 15:04:05"
)

// shownSeverities are the severities counted under their own name. The model
// writes the severity, so any other one is counted under labelOther.
var shownSeverities = []string{"high", "medium", "low"}

// ReportInput is what BuildReport renders.
type ReportInput struct {
	Cases  []Case
	Modes  []string
	Runs   int // runs per case and mode
	Result RunResult
	Header []HeaderLine // provider, model and review settings, in print order
	Now    time.Time
}

// HeaderLine is one named value of the report header.
type HeaderLine struct{ Name, Value string }

// ModeSignal is the conclusion for one mode: "yes", "none" or "unknown".
type ModeSignal struct{ Mode, Signal string }

// Report is a rendered report.
type Report struct {
	Markdown string
	Complete bool         // runs were requested and every one is complete
	Signals  []ModeSignal // one per mode, in the order of ReportInput.Modes
}

// slotID names one requested run.
type slotID struct {
	mode, caseID string
	run          int
}

// modeTally is what the slots of one mode add up to.
type modeTally struct {
	requested    int
	unstructured int      // complete runs without structured findings
	missing      []string // one list item per incomplete run
	scored       []ScoredRun
	lined        bool     // some complete run has a finding with a line
	unreadable   bool     // some complete run that the signal rests on is unstructured
	rows         []string // the per-case table
}

// BuildReport renders the report of one eval. A report over no cases, no modes
// or no runs is not complete. Otherwise completeness comes from the slots
// alone: a requested run that has no slot is incomplete. Nothing the model
// wrote gets into the text.
func BuildReport(in ReportInput) Report {
	slots := make(map[slotID]Slot, len(in.Result.Slots))
	for _, s := range in.Result.Slots {
		slots[slotID{s.Mode, s.CaseID, s.Run}] = s
	}

	var b strings.Builder
	writeReportHeader(&b, in)
	report := Report{Complete: len(in.Cases) > 0 && len(in.Modes) > 0 && in.Runs >= 1}
	for _, mode := range in.Modes {
		t := tallyMode(in, mode, slots)
		score := AggregateFor(in.Cases, t.scored)
		signal := signalOf(t, score)

		b.WriteString("\n" + modeHeading + mode + "\n")
		writeCompletion(&b, t)
		writeRates(&b, score)
		writeUnmatched(&b, score)
		writeCaseTable(&b, t.rows)
		fmt.Fprintf(&b, "\n%s\n\n%s%s\n\n%s\n", signalHeading, signalPrefix, signal, signalNotes[signal])

		report.Complete = report.Complete && len(t.missing) == 0
		report.Signals = append(report.Signals, ModeSignal{Mode: mode, Signal: signal})
	}
	report.Markdown = b.String()
	return report
}

// WriteReport writes r for the report path and returns the path it wrote: path
// itself for a complete report, the .incomplete.md sibling otherwise.
func WriteReport(path string, r Report) (string, error) {
	if err := evalfile.WriteReport(path, r.Markdown, r.Complete); err != nil {
		return "", fmt.Errorf("qualityeval: %w", err)
	}
	return evalfile.ReportFilePath(path, r.Complete), nil
}

// tallyMode walks every requested run of mode, case by case.
func tallyMode(in ReportInput, mode string, slots map[slotID]Slot) modeTally {
	var t modeTally
	paired := pairedIDs(in.Cases)
	for _, c := range in.Cases {
		decides := c.Kind == kindControl || paired[c.ID]
		cells := make([]string, 0, max(in.Runs, 0))
		unmatched := 0
		for run := 1; run <= in.Runs; run++ {
			s, ok := slots[slotID{mode, c.ID, run}]
			if !ok {
				s = Slot{Reason: reasonNotRun}
			}
			t.requested++
			if !s.Complete {
				t.missing = append(t.missing, fmt.Sprintf(missingItem, c.ID, run, cmp.Or(s.Reason, reasonUnknown)))
				cells = append(cells, cellIncomplete)
				continue
			}
			t.unreadable = t.unreadable || decides && !s.Structured
			m := MatchFindings(c.Regions, s.Findings)
			unmatched += len(m.Unmatched)
			cells = append(cells, t.add(c, s, m))
		}
		t.rows = append(t.rows, fmt.Sprintf("| %s | %s | %d | %s | %d |",
			c.ID, c.Kind, len(c.Regions), strings.Join(cells, ", "), unmatched))
	}
	return t
}

// add counts the complete run s of c, matched as m, and returns its table cell.
func (t *modeTally) add(c Case, s Slot, m Match) string {
	t.scored = append(t.scored, ScoredRun{Case: c, Findings: s.Findings})
	t.lined = t.lined || len(s.Findings) > m.NoLine
	if !s.Structured {
		t.unstructured++
		return cellUnstruct
	}
	hits := 0
	for _, hit := range m.Hit {
		if hit {
			hits++
		}
	}
	return strconv.Itoa(hits)
}

// signalOf applies the rules of REQ-06 in order. The overall recall takes no
// part: only a defect case with a control case can show that the review tells
// them apart. The two rates are compared as exact fractions, so rounding cannot
// change the conclusion.
func signalOf(t modeTally, s Score) string {
	switch {
	case len(t.missing) > 0 || s.Paired.Den == 0 || s.Alarm.Den == 0 || !t.lined || t.unreadable:
		return signalUnknown
	case s.Paired.Num*s.Alarm.Den <= s.Alarm.Num*s.Paired.Den:
		return signalNone
	default:
		return signalYes
	}
}

// writeReportHeader writes the title and the header: the time, the caller's
// lines, then what was requested.
func writeReportHeader(b *strings.Builder, in ReportInput) {
	// Header text is configuration: keep it on one line and out of the markup.
	asText := strings.NewReplacer("\r", " ", "\n", " ", "&", "&amp;", "<", "&lt;", ">", "&gt;")
	b.WriteString(reportTitle + "\n\n")
	writeItem(b, labelTime, in.Now.UTC().Format(headerTimeShape))
	for _, h := range in.Header {
		writeItem(b, asText.Replace(h.Name), cmp.Or(asText.Replace(h.Value), valueUnset))
	}
	writeItem(b, labelModes, strings.Join(in.Modes, ", "))
	writeItem(b, labelCases, strconv.Itoa(len(in.Cases)))
	writeItem(b, labelRuns, strconv.Itoa(in.Runs))
	b.WriteString(templateNote + "\n")
}

// writeItem writes one "label：value" list item.
func writeItem(b *strings.Builder, label, value string) {
	fmt.Fprintf(b, "- %s：%s\n", label, value)
}

// writeCompletion writes the counts of one mode and its incomplete runs.
func writeCompletion(b *strings.Builder, t modeTally) {
	prefix := ""
	if len(t.missing) > 0 {
		prefix = incompleteMark
	}
	fmt.Fprintf(b, "\n%s\n\n%s"+completionLine+"\n",
		statusHeading, prefix, t.requested, len(t.scored), len(t.missing), t.unstructured)
	if len(t.missing) > 0 {
		b.WriteString("\n" + strings.Join(t.missing, "\n") + "\n")
	}
}

// writeRates writes the four recall rates and the alarm rate.
func writeRates(b *strings.Builder, s Score) {
	b.WriteString("\n" + ratesHeading + "\n\n")
	writeItem(b, labelRecall, shownFraction(s.Recall))
	writeItem(b, kindPlanted, shownFraction(s.Planted))
	writeItem(b, kindReverted, shownFraction(s.Reverted))
	writeItem(b, labelPaired, shownFraction(s.Paired))
	writeItem(b, labelAlarm, shownFraction(s.Alarm))
}

// shownFraction renders r as "num/den（pct%）", the percentage rounded half up
// to a whole number as in the tool selection report, or n/a without a chance.
func shownFraction(r Rate) string {
	if r.Den == 0 {
		return rateNoChance
	}
	return fmt.Sprintf("%d/%d（%d%%）", r.Num, r.Den, (r.Num*200+r.Den)/(2*r.Den))
}

// writeUnmatched writes the unmatched findings by severity and the findings
// without a line.
func writeUnmatched(b *strings.Builder, s Score) {
	b.WriteString("\n" + unmatchedHeading + "\n\n")
	other := 0
	for _, n := range s.Unmatched {
		other += n
	}
	for _, severity := range shownSeverities {
		writeItem(b, severity, strconv.Itoa(s.Unmatched[severity]))
		other -= s.Unmatched[severity]
	}
	writeItem(b, labelOther, strconv.Itoa(other))
	writeItem(b, labelNoLine, strconv.Itoa(s.NoLine))
}

// writeCaseTable writes the per-case table.
func writeCaseTable(b *strings.Builder, rows []string) {
	b.WriteString("\n" + tableHeading + "\n\n" + tableColumns + "\n")
	for _, row := range rows {
		b.WriteString(row + "\n")
	}
}
