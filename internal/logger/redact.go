package logger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"
)

// redactedMarker replaces every occurrence of a secret in a log record.
const redactedMarker = "[redacted]"

// minSecretLen is the shortest secret that is redacted. A shorter string would
// also match ordinary words and digits and mangle unrelated log text, while
// real credentials (access tokens, API keys) are far longer than this.
const minSecretLen = 6

// redactor replaces secret strings in rendered log records.
//
// Redaction runs on the final bytes of each record, after the JSON handler has
// rendered it, so the type of an attribute value (string, error, struct,
// pointer, map) does not matter. Each secret is replaced in its raw form and in
// its JSON-escaped forms (quotes, backslashes, control characters, and the
// \u0026 \u003c \u003e escapes of &, < and >), and in the form a JSON string logged inside a
// JSON string takes (escaped twice). It also covers the
// strconv.Quote form that %q prints, plain and JSON-escaped again. One value type is rendered
// differently before it reaches the bytes: a []byte becomes base64, so
// replaceAttr turns a []byte holding a secret into text first.
//
// Out of scope: encoded forms of a secret (base64, URL-encoding, hex) other
// than that []byte case, and a secret split across attributes or records.
type redactor struct {
	replacer *strings.Replacer
	secrets  []string
}

// newRedactor keeps the secrets of at least minSecretLen bytes. It returns nil
// when nothing is left to redact.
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
	// Longest form first, so a secret that contains another one is replaced whole.
	forms := secretForms(kept)
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	pairs := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		pairs = append(pairs, form, redactedMarker)
	}
	return &redactor{replacer: strings.NewReplacer(pairs...), secrets: kept}
}

// secretForms returns every distinct rendering of each secret that can appear
// in a JSON log line.
func secretForms(secrets []string) []string {
	var forms []string
	seen := map[string]bool{}
	add := func(form string) {
		if len(form) >= minSecretLen && !seen[form] {
			seen[form] = true
			forms = append(forms, form)
		}
	}
	for _, s := range secrets {
		add(s)
		add(jsonEscaped(s, true))
		add(jsonEscaped(s, false))
		// A JSON string logged inside a JSON string is escaped twice, and either
		// encoder may or may not escape &, < and >.
		for _, inner := range []bool{true, false} {
			once := jsonEscaped(s, inner)
			add(jsonEscaped(once, true))
			add(jsonEscaped(once, false))
		}
		// %q and url.Error print a secret as strconv.Quote does; the JSON handler
		// then escapes that text a second time.
		quoted := strconv.Quote(s)
		quoted = quoted[1 : len(quoted)-1]
		add(quoted)
		add(jsonEscaped(quoted, true))
		add(jsonEscaped(quoted, false))
	}
	return forms
}

// jsonEscaped returns s as it appears between the quotes of a JSON string,
// with or without encoding/json's HTML escaping of &, < and >.
func jsonEscaped(s string, escapeHTML bool) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(escapeHTML)
	if err := enc.Encode(s); err != nil {
		return s
	}
	return strings.TrimSuffix(strings.TrimSuffix(buf.String(), "\n"), `"`)[1:]
}

func (r *redactor) contains(s string) bool {
	for _, secret := range r.secrets {
		if strings.Contains(s, secret) {
			return true
		}
	}
	return false
}

// replaceAttr is the handler's ReplaceAttr: it makes a value whose JSON form
// hides a secret (a []byte, alone or inside a struct, encodes as base64)
// render as its text form, which the byte-level pass then redacts. A value
// whose JSON form already shows the secret keeps its shape.
func (r *redactor) replaceAttr(_ []string, a slog.Attr) slog.Attr {
	if a.Value.Kind() != slog.KindAny {
		return a
	}
	v := a.Value.Any()
	if _, isError := v.(error); isError {
		return a
	}
	shown := fmt.Sprintf("%s", v)
	if !r.contains(shown) {
		return a
	}
	if encoded, err := json.Marshal(v); err == nil && r.contains(string(encoded)) {
		return a
	}
	a.Value = slog.StringValue(shown)
	return a
}

// redactingWriter redacts each Write. The JSON handler writes one complete
// record per Write, so a secret never straddles two calls.
type redactingWriter struct {
	w io.Writer
	r *redactor
}

func (rw redactingWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(rw.w, rw.r.replacer.Replace(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
