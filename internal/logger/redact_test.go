package logger

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

const testSecret = "fake-secret-value-123"

func logLines(t *testing.T, secrets []string, emit func(l *Logger)) string {
	t.Helper()
	var buf bytes.Buffer
	emit(NewRedactingWithWriter(slog.LevelDebug, "", &buf, secrets))
	return buf.String()
}

type holder struct {
	Name string
	Deep map[string][]string
}

func TestRedaction_RemovesSecretEverywhere(t *testing.T) {
	for _, tc := range []struct {
		name string
		emit func(l *Logger)
	}{
		{"message", func(l *Logger) { l.Info("failed with " + testSecret) }},
		{"warnf", func(l *Logger) { l.Warnf("failed with %s", testSecret) }},
		{"string attr", func(l *Logger) { l.Warn("m", "error", "body "+testSecret) }},
		{"error attr", func(l *Logger) { l.Warn("m", "error", errors.New("boom "+testSecret)) }},
		{"wrapped error attr", func(l *Logger) { l.Info("m", "error", fmt.Errorf("wrap: %w", errors.New(testSecret))) }},
		{"nested attr", func(l *Logger) {
			l.Info("m", "h", holder{Name: "x", Deep: map[string][]string{"k": {"a", testSecret}}})
		}},
		{"group attr", func(l *Logger) { l.Info("m", slog.Group("g", slog.String("k", testSecret))) }},
		{"slice attr", func(l *Logger) { l.Info("m", "v", []string{"a", testSecret}) }},
		{"debug level", func(l *Logger) { l.Debug("m", "error", testSecret) }},
		{"error level", func(l *Logger) { l.Error("m", "error", testSecret) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := logLines(t, []string{testSecret}, tc.emit)
			if strings.Contains(out, testSecret) {
				t.Errorf("secret leaked: %s", out)
			}
			if !strings.Contains(out, "[redacted]") {
				t.Errorf("marker missing: %s", out)
			}
		})
	}
}

func TestRedaction_SecretTwiceAndTwoSecrets(t *testing.T) {
	out := logLines(t, []string{testSecret, "other-secret-456"}, func(l *Logger) {
		l.Info(testSecret+" and "+testSecret, "k", "other-secret-456 x "+testSecret)
	})
	if strings.Contains(out, testSecret) || strings.Contains(out, "other-secret-456") {
		t.Errorf("secret leaked: %s", out)
	}
	if n := strings.Count(out, "[redacted]"); n != 4 {
		t.Errorf("marker count = %d, want 4: %s", n, out)
	}
}

func TestRedaction_ShortAndEmptySecretsIgnored(t *testing.T) {
	out := logLines(t, []string{"", "abc", "short"}, func(l *Logger) {
		l.Info("abc short text", "k", "abc")
	})
	if strings.Contains(out, "[redacted]") {
		t.Errorf("short secret was redacted: %s", out)
	}
}

func TestRedaction_NoSecretsIsByteIdentical(t *testing.T) {
	emit := func(l *Logger) {
		l.Info("m", "k", "v", "err", errors.New("e"), "h", holder{Name: "n"})
		l.Warnf("x %d", 1)
	}
	strip := func(s string) string { // drop the time field, the only varying part
		var b strings.Builder
		for _, line := range strings.Split(s, "\n") {
			if i := strings.Index(line, `"level"`); i >= 0 {
				line = line[i:]
			}
			b.WriteString(line + "\n")
		}
		return b.String()
	}
	var plain bytes.Buffer
	emit(NewWithWriter(slog.LevelDebug, "", &plain))
	for _, secrets := range [][]string{nil, {}, {"", "abc"}} {
		if got, want := strip(logLines(t, secrets, emit)), strip(plain.String()); got != want {
			t.Errorf("secrets %v: output differs\n got: %s\nwant: %s", secrets, got, want)
		}
	}
}

type formatterErr struct{ detail string }

func (e formatterErr) Error() string { return "formatter error: " + e.detail }

// Format renders something other than Error(), as fmt.Formatter allows; the
// log handler writes Error().
func (e formatterErr) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte("formatted")) }

type withBytes struct {
	Name string
	Raw  []byte
}

type secretHolder struct{ Token *string }

type outerHolder struct {
	Label string
	Inner secretHolder
}

func TestRedaction_ValueTypesDoNotMatter(t *testing.T) {
	htmlSecret := "tok&en<with>html-chars-1"
	quoted := `quote"and\back-slash-9`
	for _, tc := range []struct {
		name   string
		secret string
		emit   func(l *Logger)
		extra  []string // other renderings of the secret that must not appear
	}{
		{"bytes alone", testSecret, func(l *Logger) { l.Info("m", "b", []byte("x "+testSecret)) },
			[]string{base64.StdEncoding.EncodeToString([]byte("x " + testSecret))}},
		{"bytes in struct", testSecret, func(l *Logger) { l.Info("m", "h", withBytes{Name: "n", Raw: []byte(testSecret)}) },
			[]string{base64.StdEncoding.EncodeToString([]byte(testSecret))}},
		{"formatter error", testSecret, func(l *Logger) { l.Info("m", "error", formatterErr{detail: testSecret}) }, nil},
		{"nested pointer with html chars", htmlSecret, func(l *Logger) {
			s := "x " + htmlSecret
			l.Info("m", "h", outerHolder{Label: "l", Inner: secretHolder{Token: &s}})
		}, nil},
		{"html chars in plain string", htmlSecret, func(l *Logger) { l.Info("m "+htmlSecret, "k", htmlSecret) }, nil},
		{"quote and backslash", quoted, func(l *Logger) { l.Info("m", "k", "a "+quoted, "h", holder{Name: quoted}) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := logLines(t, []string{tc.secret}, tc.emit)
			escaped, _ := json.Marshal(tc.secret)
			for _, form := range append([]string{tc.secret, strings.Trim(string(escaped), `"`)}, tc.extra...) {
				if strings.Contains(out, form) {
					t.Errorf("secret form %q leaked: %s", form, out)
				}
			}
			var record map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &record); err != nil {
				t.Errorf("redacted record is not valid JSON: %v: %s", err, out)
			}
		})
	}
}

// A secret holding a quote, a backslash or a control byte is written
// differently by %q (strconv.Quote), and again differently once the JSON
// handler escapes that text.
func TestRedaction_RemovesGoQuotedForms(t *testing.T) {
	const quirky = "fake\"quote\\back\x01slash-value"
	quoted := strconv.Quote(quirky)
	interior := quoted[1 : len(quoted)-1]

	for _, tc := range []struct {
		name string
		emit func(l *Logger)
	}{
		{"Warnf %q", func(l *Logger) { l.Warnf("failed: %q", quirky) }},
		{"url.Error style", func(l *Logger) {
			err := &url.Error{Op: "Get", URL: "https://host/path?token=" + quirky, Err: errors.New("refused")}
			l.Warnf("request failed: %q", err.URL)
		}},
		{"Sprintf %q in attr", func(l *Logger) { l.Warn("m", "error", fmt.Sprintf("%q", quirky)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := logLines(t, []string{quirky}, tc.emit)
			var record map[string]any
			if err := json.Unmarshal([]byte(out), &record); err != nil {
				t.Fatalf("not JSON: %v: %s", err, out)
			}
			if shown := fmt.Sprint(record["msg"], record["error"]); strings.Contains(shown, interior) {
				t.Errorf("Go-quoted secret leaked: %s", out)
			}
			if !strings.Contains(out, redactedMarker) {
				t.Errorf("want redaction marker in %s", out)
			}
		})
	}
}

// A JSON string logged inside a JSON string is escaped twice: the inner
// encoding writes \u0001, \u003c, \u0026 and \u003e, and the log handler then
// doubles each backslash.
func TestRedaction_RemovesDoublyJSONEscapedForms(t *testing.T) {
	const quirky = "fake<tag>&\x01\"quote\\back-value"
	for _, tc := range []struct {
		name       string
		escapeHTML bool
	}{
		{"inner with HTML escaping", true},
		{"inner without HTML escaping", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inner bytes.Buffer
			enc := json.NewEncoder(&inner)
			enc.SetEscapeHTML(tc.escapeHTML)
			if err := enc.Encode(map[string]string{"token": quirky}); err != nil {
				t.Fatal(err)
			}
			payload := strings.TrimSpace(inner.String())
			out := logLines(t, []string{quirky}, func(l *Logger) { l.Warn("m", "body", payload) })

			// The doubly escaped form is what a second Marshal of the payload produces.
			doubled, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			singleEscaped, _ := json.Marshal(quirky)
			if strings.Contains(out, string(singleEscaped[1:len(singleEscaped)-1])) {
				t.Errorf("secret leaked in single-escaped form: %s", out)
			}
			if !strings.Contains(string(doubled), `\\u0001`) && tc.escapeHTML {
				t.Fatalf("fixture does not carry the double escape: %s", doubled)
			}
			if strings.Contains(out, `\\u0001`) {
				t.Errorf("secret leaked in doubly escaped form: %s", out)
			}
			if !strings.Contains(out, redactedMarker) {
				t.Errorf("want redaction marker in %s", out)
			}
		})
	}
}
