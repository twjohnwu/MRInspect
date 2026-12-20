package logger

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
)

// redactedMarker replaces every occurrence of a secret in a log record.
const redactedMarker = "[redacted]"

// minSecretLen is the shortest secret that is redacted. A shorter string would
// also match ordinary words and digits and mangle unrelated log text, while
// real credentials (access tokens, API keys) are far longer than this.
const minSecretLen = 6

// redactor replaces secret strings in log text.
type redactor struct {
	replacer *strings.Replacer
	secrets  []string
}

// newRedactor keeps the secrets of at least minSecretLen bytes, longest first
// so a secret that contains another one is replaced whole. It returns nil when
// nothing is left to redact.
func newRedactor(secrets []string) *redactor {
	var kept []string
	seen := map[string]bool{}
	for _, s := range secrets {
		if len(s) >= minSecretLen && !seen[s] {
			seen[s] = true
			kept = append(kept, s)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	sort.SliceStable(kept, func(i, j int) bool { return len(kept[i]) > len(kept[j]) })
	pairs := make([]string, 0, 2*len(kept))
	for _, s := range kept {
		pairs = append(pairs, s, redactedMarker)
	}
	return &redactor{replacer: strings.NewReplacer(pairs...), secrets: kept}
}

func (r *redactor) text(s string) string { return r.replacer.Replace(s) }

func (r *redactor) contains(s string) bool {
	for _, secret := range r.secrets {
		if strings.Contains(s, secret) {
			return true
		}
	}
	return false
}

// attr returns a with every secret removed from its key and value. Strings and
// groups are handled directly. Any other value (an error, a struct, a map) is
// checked through its formatted and its JSON form, and replaced by the
// redacted text only when a secret shows up, so clean values keep their shape.
func (r *redactor) attr(a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	a.Key = r.text(a.Key)
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(r.text(a.Value.String()))
	case slog.KindGroup:
		group := a.Value.Group()
		redacted := make([]slog.Attr, len(group))
		for i, member := range group {
			redacted[i] = r.attr(member)
		}
		a.Value = slog.GroupValue(redacted...)
	case slog.KindAny:
		v := a.Value.Any()
		formatted := fmt.Sprintf("%+v", v)
		if r.contains(formatted) {
			a.Value = slog.StringValue(r.text(formatted))
		} else if encoded, err := json.Marshal(v); err == nil && r.contains(string(encoded)) {
			a.Value = slog.StringValue(r.text(string(encoded)))
		}
	}
	return a
}

// redactingHandler wraps a slog.Handler and redacts every record before the
// wrapped handler sees it.
type redactingHandler struct {
	inner slog.Handler
	r     *redactor
}

func (h redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h redactingHandler) Handle(ctx context.Context, rec slog.Record) error {
	out := slog.NewRecord(rec.Time, rec.Level, h.r.text(rec.Message), rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.r.attr(a))
		return true
	})
	return h.inner.Handle(ctx, out)
}

func (h redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	redacted := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		redacted[i] = h.r.attr(a)
	}
	return redactingHandler{inner: h.inner.WithAttrs(redacted), r: h.r}
}

func (h redactingHandler) WithGroup(name string) slog.Handler {
	return redactingHandler{inner: h.inner.WithGroup(name), r: h.r}
}
