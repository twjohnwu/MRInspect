package toolselecteval

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// normalVariant is the variant name of the unmodified tool definitions.
const normalVariant = "normal"

// degradedPrefix starts the variant name of a degraded run: "degraded:<tool>".
const degradedPrefix = "degraded:"

// signalMinDrop is the number of strict hits the degraded variant must lose
// (and the normal variant must reach) before the check reports a signal.
// Three runs is about 17 percentage points of 18, which keeps run-to-run
// variance on one question from reading as a signal.
const signalMinDrop = 3

// Fixed vocabulary for tool results in the report.
const (
	resultNone       = "none"
	resultOther      = "other"
	resultIncomplete = "-"
	rateUnavailable  = "n/a"
)

// incompleteSuffix replaces the report file's extension for an incomplete report.
const incompleteSuffix = ".incomplete.md"

// Header is the identifying information at the top of a report.
type Header struct {
	GeneratedAt     time.Time // UTC
	Provider        string
	Model           string
	RunsPerQuestion int
	ToolsHash       string
	ToolNames       []string // the three tool names, sorted
	Questions       int
}

// tally counts completed runs and hits.
type tally struct{ done, strict, tool int }

func (t *tally) add(s Slot) {
	if s.Record == nil {
		return
	}
	o := Score(s.Question, *s.Record)
	t.done++
	if o.StrictHit {
		t.strict++
	}
	if o.ToolHit {
		t.tool++
	}
}

// questionRuns groups the slots of one question in one variant.
type questionRuns struct {
	q     Question
	slots []Slot
}

// BuildReport renders the markdown report. complete is true when every
// requested run completed.
func BuildReport(header Header, result Result, opts Options) (text string, complete bool) {
	normal := variantQuestions(result.Slots, normalVariant)
	incomplete := result.Incomplete()

	var b strings.Builder
	writeHeader(&b, header)
	writeStatus(&b, result, incomplete)
	writeOverall(&b, normal)
	writeGroups(&b, header, normal)
	writePerQuestion(&b, header, normal)
	if opts.Degrade != "" {
		writeDiscrimination(&b, result.Slots, opts.Degrade)
	}
	return b.String(), incomplete == 0
}

// incompletePath is the .incomplete.md sibling of the report path.
func incompletePath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + incompleteSuffix
}

// ReportFilePath returns the path WriteReport writes for (path, complete):
// path itself for a complete report, the .incomplete.md sibling otherwise.
func ReportFilePath(path string, complete bool) string {
	if complete {
		return path
	}
	return incompletePath(path)
}

// WriteReport writes a complete report to path and removes the sibling
// .incomplete.md; an incomplete one goes only to the .incomplete.md path.
func WriteReport(path, text string, complete bool) error {
	sidecar := incompletePath(path)
	if !complete {
		return writeAtomic(sidecar, text)
	}
	if err := writeAtomic(path, text); err != nil {
		return err
	}
	if err := os.Remove(sidecar); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove %s: %w", sidecar, err)
	}
	return nil
}

// writeAtomic writes text to a temp file in path's directory, then renames it.
func writeAtomic(path, text string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp report: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp report: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp report: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("chmod temp report: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename report to %s: %w", path, err)
	}
	return nil
}

// variantQuestions groups one variant's slots by question, in order of
// first appearance.
func variantQuestions(slots []Slot, variant string) []questionRuns {
	var out []questionRuns
	index := map[string]int{}
	for _, s := range slots {
		if s.Variant != variant {
			continue
		}
		i, ok := index[s.Question.ID]
		if !ok {
			i = len(out)
			index[s.Question.ID] = i
			out = append(out, questionRuns{q: s.Question})
		}
		out[i].slots = append(out[i].slots, s)
	}
	return out
}

// formatRate renders hits/done as "hits/done（pct%）", rounded to an
// integer percentage, or n/a when nothing completed.
func formatRate(hits, done int) string {
	if done == 0 {
		return rateUnavailable
	}
	pct := (hits*200 + done) / (2 * done)
	return fmt.Sprintf("%d/%d（%d%%）", hits, done, pct)
}

// displayTool maps a model-reported tool name to the fixed vocabulary.
func displayTool(names []string, tool string) string {
	switch {
	case tool == "":
		return resultNone
	case slices.Contains(names, tool):
		return tool
	default:
		return resultOther
	}
}

func writeHeader(b *strings.Builder, h Header) {
	b.WriteString("# MCP 工具選擇評測\n\n")
	fmt.Fprintf(b, "- 產生時間（UTC）：%s\n", h.GeneratedAt.UTC().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(b, "- provider：%s\n", h.Provider)
	fmt.Fprintf(b, "- 模型：%s\n", h.Model)
	fmt.Fprintf(b, "- 每題次數：%d\n", h.RunsPerQuestion)
	fmt.Fprintf(b, "- 工具定義雜湊：%s\n", h.ToolsHash)
	fmt.Fprintf(b, "- 題數：%d\n\n", h.Questions)
}

func writeStatus(b *strings.Builder, r Result, incomplete int) {
	total := len(r.Slots)
	prefix := ""
	if incomplete > 0 {
		prefix = "INCOMPLETE "
	}
	fmt.Fprintf(b, "%s完成狀況：要求 %d 次，完成 %d 次，未完成 %d 次\n", prefix, total, total-incomplete, incomplete)
	if incomplete > 0 {
		var ids []string
		for _, s := range r.Slots {
			if s.Record == nil && !slices.Contains(ids, s.Question.ID) {
				ids = append(ids, s.Question.ID)
			}
		}
		fmt.Fprintf(b, "未完成的題目：%s\n", strings.Join(ids, ", "))
	}
	b.WriteString("\n")
}

func tallyQuestions(qs []questionRuns) tally {
	var t tally
	for _, qr := range qs {
		for _, s := range qr.slots {
			t.add(s)
		}
	}
	return t
}

func writeOverall(b *strings.Builder, qs []questionRuns) {
	t := tallyQuestions(qs)
	b.WriteString("## 整體命中率\n\n")
	fmt.Fprintf(b, "- 嚴格命中率：%s\n", formatRate(t.strict, t.done))
	fmt.Fprintf(b, "- 工具命中率：%s\n\n", formatRate(t.tool, t.done))
}

func writeGroups(b *strings.Builder, h Header, qs []questionRuns) {
	b.WriteString("## 依標註工具分組\n\n")
	b.WriteString("| 標註工具 | 題數 | 完成次數 | 嚴格命中率 | 工具命中率 |\n|---|---|---|---|---|\n")
	for _, label := range append(slices.Clone(h.ToolNames), noTool) {
		var group []questionRuns
		for _, qr := range qs {
			if qr.q.Tool == label {
				group = append(group, qr)
			}
		}
		t := tallyQuestions(group)
		fmt.Fprintf(b, "| %s | %d | %d | %s | %s |\n", label, len(group), t.done,
			formatRate(t.strict, t.done), formatRate(t.tool, t.done))
	}
	b.WriteString("\n")
}

func writePerQuestion(b *strings.Builder, h Header, qs []questionRuns) {
	b.WriteString("## 逐題結果\n\n")
	b.WriteString("| id | 語言 | 標註工具 | 每一次的結果 | 嚴格命中 | 不一致 |\n|---|---|---|---|---|---|\n")
	for _, qr := range qs {
		var t tally
		var results []string
		seen := map[string]bool{}
		for _, s := range qr.slots {
			t.add(s)
			if s.Record == nil {
				results = append(results, resultIncomplete)
				continue
			}
			shown := displayTool(h.ToolNames, s.Record.Tool)
			results = append(results, shown)
			seen[shown] = true
		}
		inconsistent := "no"
		if len(seen) > 1 {
			inconsistent = "yes"
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n", qr.q.ID, qr.q.Lang, qr.q.Tool,
			strings.Join(results, ", "), formatRate(t.strict, t.done), inconsistent)
	}
	b.WriteString("\n")
}

// signalVerdict applies REQ-06's rules in order and returns the verdict
// line plus a one-line explanation.
func signalVerdict(normal, degraded tally, normalRuns, degradedRuns int) (verdict, why string) {
	missing := (normalRuns - normal.done) + (degradedRuns - degraded.done)
	switch {
	case missing > 0:
		return "signal: unknown", fmt.Sprintf("還缺 %d 次，無法判定。", missing)
	case normal.strict < signalMinDrop:
		return "signal: none", "原本的命中率太低，無法比較。"
	case degraded.strict <= normal.strict-signalMinDrop:
		return "signal: yes", fmt.Sprintf("說明變差後嚴格命中次數下降至少 %d 次。", signalMinDrop)
	default:
		return "signal: none", "這個量測分不出說明的好壞。"
	}
}

func writeDiscrimination(b *strings.Builder, slots []Slot, tool string) {
	var normal, degraded tally
	var normalRuns, degradedRuns int
	for _, s := range slots {
		if s.Question.Tool != tool {
			continue
		}
		switch s.Variant {
		case normalVariant:
			normalRuns++
			normal.add(s)
		case degradedPrefix + tool:
			degradedRuns++
			degraded.add(s)
		}
	}
	verdict, why := signalVerdict(normal, degraded, normalRuns, degradedRuns)
	b.WriteString("## 鑑別力檢查\n\n")
	fmt.Fprintf(b, "標註工具為 %s 的題目，兩輪的嚴格命中率：\n\n", tool)
	fmt.Fprintf(b, "- normal：%s\n", formatRate(normal.strict, normal.done))
	fmt.Fprintf(b, "- %s%s：%s\n\n", degradedPrefix, tool, formatRate(degraded.strict, degraded.done))
	fmt.Fprintf(b, "%s\n\n%s\n", verdict, why)
}
