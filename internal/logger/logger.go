package logger

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"
)

type APICallMetric struct {
	Service    string      `json:"service"`
	Endpoint   string      `json:"endpoint"`
	DurationMs int64       `json:"durationMs"`
	Success    bool        `json:"success"`
	Error      string      `json:"error,omitempty"`
	Timestamp  int64       `json:"timestamp"`
	Usage      *TokenUsage `json:"usage,omitempty"`
}

type TokenUsage struct {
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
}

type StepMetric struct {
	Step       string         `json:"step"`
	DurationMs *int64         `json:"durationMs,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	Timestamp  int64          `json:"timestamp"`
}

type ErrorMetric struct {
	Type      string `json:"type"`
	Stage     string `json:"stage"`
	Category  string `json:"category"`
	Error     string `json:"error"`
	Timestamp int64  `json:"timestamp"`
}

type Metrics struct {
	StartTimeMs       int64           `json:"startTimeMs"`
	EndTimeMs         int64           `json:"endTimeMs,omitempty"`
	MrID              int             `json:"mrId,omitempty"`
	ProjectID         int             `json:"projectId,omitempty"`
	Success           bool            `json:"success"`
	TotalDurMs        int64           `json:"totalDurationMs,omitempty"`
	UsageUnknownCalls int             `json:"usageUnknownCalls,omitempty"`
	APICalls          []APICallMetric `json:"apiCalls"`
	Steps             []StepMetric    `json:"steps"`
	Errors            []ErrorMetric   `json:"errors"`
}

type ReviewSummary struct {
	TotalDuration string `json:"totalDuration"`
	APICalls      struct {
		Total      int   `json:"total"`
		Successful int   `json:"successful"`
		Failed     int   `json:"failed"`
		AvgDurMs   int64 `json:"avgDurationMs"`
	} `json:"apiCalls"`
	Errors int `json:"errors"`
	Steps  int `json:"steps"`
}

type Logger struct {
	slog        *slog.Logger
	metricsMu   sync.Mutex
	metrics     Metrics
	metricsFile string
}

func New(level slog.Level, metricsFile string) *Logger {
	return NewWithWriter(level, metricsFile, os.Stdout)
}

func NewWithWriter(level slog.Level, metricsFile string, w io.Writer) *Logger {
	return NewRedactingWithWriter(level, metricsFile, w, nil)
}

// NewRedactingWithWriter is NewWithWriter with secret redaction: every
// occurrence of each secret is replaced by "[redacted]" in the rendered bytes of
// each record (see redactor for the forms covered and what is out of scope)
// before it is written. Secrets shorter than
// minSecretLen bytes are ignored; with none left the output is identical to
// NewWithWriter's. The metrics (MetricsSnapshot, SaveMetrics) are not redacted.
func NewRedactingWithWriter(level slog.Level, metricsFile string, w io.Writer, secrets []string) *Logger {
	opts := &slog.HandlerOptions{Level: level}
	if r := newRedactor(secrets); r != nil {
		w = redactingWriter{w: w, r: r}
		opts.ReplaceAttr = r.replaceAttr
	}
	handler := slog.NewJSONHandler(w, opts)
	return &Logger{
		slog:        slog.New(handler),
		metricsFile: metricsFile,
		metrics: Metrics{
			APICalls: []APICallMetric{},
			Steps:    []StepMetric{},
			Errors:   []ErrorMetric{},
		},
	}
}

// Slog returns the underlying slog logger, with the same level, format and
// redaction as the Logger itself.
func (l *Logger) Slog() *slog.Logger {
	return l.slog
}

func (l *Logger) Info(msg string, args ...any) {
	l.slog.Info(msg, args...)
}

func (l *Logger) Warn(msg string, args ...any) {
	l.slog.Warn(msg, args...)
}

// Warnf logs a printf-formatted warning with no structured attributes.
func (l *Logger) Warnf(format string, args ...any) {
	l.slog.Warn(fmt.Sprintf(format, args...))
}

func (l *Logger) Error(msg string, args ...any) {
	l.slog.Error(msg, args...)
}

func (l *Logger) Debug(msg string, args ...any) {
	l.slog.Debug(msg, args...)
}

func (l *Logger) StartReview(mrID, projectID int) {
	l.metricsMu.Lock()
	defer l.metricsMu.Unlock()
	l.metrics.StartTimeMs = time.Now().UnixMilli()
	l.metrics.MrID = mrID
	l.metrics.ProjectID = projectID
}

func (l *Logger) LogStep(step string, durationMs *int64, meta map[string]any) {
	l.metricsMu.Lock()
	defer l.metricsMu.Unlock()
	l.metrics.Steps = append(l.metrics.Steps, StepMetric{
		Step:       step,
		DurationMs: durationMs,
		Metadata:   meta,
		Timestamp:  time.Now().UnixMilli(),
	})
}

func (l *Logger) LogAPICall(service, endpoint string, durationMs int64, success bool, err error) {
	m := APICallMetric{
		Service:    service,
		Endpoint:   endpoint,
		DurationMs: durationMs,
		Success:    success,
		Timestamp:  time.Now().UnixMilli(),
	}
	if err != nil {
		m.Error = err.Error()
	}
	l.metricsMu.Lock()
	defer l.metricsMu.Unlock()
	l.metrics.APICalls = append(l.metrics.APICalls, m)
}

func (l *Logger) LogAIAPICall(service, endpoint string, durationMs int64, success bool, err error, usage *TokenUsage) {
	var recordedUsage *TokenUsage
	if usage != nil {
		usageCopy := *usage
		recordedUsage = &usageCopy
	}
	m := APICallMetric{
		Service:    service,
		Endpoint:   endpoint,
		DurationMs: durationMs,
		Success:    success,
		Timestamp:  time.Now().UnixMilli(),
		Usage:      recordedUsage,
	}
	if err != nil {
		m.Error = err.Error()
	}

	l.metricsMu.Lock()
	defer l.metricsMu.Unlock()
	if usage == nil {
		l.metrics.UsageUnknownCalls++
	}
	l.metrics.APICalls = append(l.metrics.APICalls, m)
}

// MetricsSnapshot returns the metrics collected by this logger.
func (l *Logger) MetricsSnapshot() Metrics {
	l.metricsMu.Lock()
	defer l.metricsMu.Unlock()

	metrics := l.metrics
	metrics.APICalls = make([]APICallMetric, len(l.metrics.APICalls))
	for i, call := range l.metrics.APICalls {
		metrics.APICalls[i] = call
		if call.Usage != nil {
			usage := *call.Usage
			metrics.APICalls[i].Usage = &usage
		}
	}
	metrics.Steps = make([]StepMetric, len(l.metrics.Steps))
	for i, step := range l.metrics.Steps {
		metrics.Steps[i] = step
		if step.DurationMs != nil {
			durationMs := *step.DurationMs
			metrics.Steps[i].DurationMs = &durationMs
		}
		if step.Metadata != nil {
			metrics.Steps[i].Metadata = make(map[string]any, len(step.Metadata))
			for key, value := range step.Metadata {
				metrics.Steps[i].Metadata[key] = value
			}
		}
	}
	metrics.Errors = append([]ErrorMetric(nil), l.metrics.Errors...)
	return metrics
}

func (l *Logger) LogError(errType, stage, category string, err error) {
	l.metricsMu.Lock()
	defer l.metricsMu.Unlock()
	l.metrics.Errors = append(l.metrics.Errors, ErrorMetric{
		Type:      errType,
		Stage:     stage,
		Category:  category,
		Error:     err.Error(),
		Timestamp: time.Now().UnixMilli(),
	})
}

func (l *Logger) CompleteReview(success bool, finalErr error) ReviewSummary {
	l.metricsMu.Lock()
	defer l.metricsMu.Unlock()

	now := time.Now().UnixMilli()
	l.metrics.EndTimeMs = now
	l.metrics.Success = success
	l.metrics.TotalDurMs = now - l.metrics.StartTimeMs

	summary := ReviewSummary{
		TotalDuration: formatDuration(l.metrics.TotalDurMs),
		Errors:        len(l.metrics.Errors),
		Steps:         len(l.metrics.Steps),
	}
	summary.APICalls.Total = len(l.metrics.APICalls)
	var totalDur int64
	for _, c := range l.metrics.APICalls {
		if c.Success {
			summary.APICalls.Successful++
		} else {
			summary.APICalls.Failed++
		}
		totalDur += c.DurationMs
	}
	if summary.APICalls.Total > 0 {
		summary.APICalls.AvgDurMs = totalDur / int64(summary.APICalls.Total)
	}
	return summary
}

func (l *Logger) SaveMetrics() error {
	l.metricsMu.Lock()
	metrics := l.metrics
	l.metricsMu.Unlock()

	var history []Metrics
	if data, err := os.ReadFile(l.metricsFile); err == nil {
		_ = json.Unmarshal(data, &history)
	}
	history = append(history, metrics)
	if len(history) > 100 {
		history = history[len(history)-100:]
	}
	data, err := json.MarshalIndent(history, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(l.metricsFile, data, 0644)
}

func formatDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}
