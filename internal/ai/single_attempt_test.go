package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"mrinspect/internal/config"
)

// TestProvider_SingleAttemptSendsOneRequest verifies REQ-02 / S-16: with
// RetryAttempts = 1 and DisableSDKRetry = true, one Generate call sends
// exactly one HTTP request to every provider, even when the server always
// answers 429. With the switch off the Anthropic SDK retries on its own.
func TestProvider_SingleAttemptSendsOneRequest(t *testing.T) {
	cases := []struct {
		name            string
		provider        config.AIProvider
		disableRetry    bool
		wantMoreThanOne bool
		seams           func(server *httptest.Server) providerSeams
	}{
		{
			name:         "anthropic switch on",
			provider:     config.ProviderAnthropic,
			disableRetry: true,
			seams: func(s *httptest.Server) providerSeams {
				return providerSeams{Anthropic: []AnthropicOption{WithAnthropicBaseURL(s.URL), WithAnthropicHTTPClient(s.Client())}}
			},
		},
		{
			name:            "anthropic switch off",
			provider:        config.ProviderAnthropic,
			disableRetry:    false,
			wantMoreThanOne: true,
			seams: func(s *httptest.Server) providerSeams {
				return providerSeams{Anthropic: []AnthropicOption{WithAnthropicBaseURL(s.URL), WithAnthropicHTTPClient(s.Client())}}
			},
		},
		{
			name:         "openai switch on",
			provider:     config.ProviderOpenAI,
			disableRetry: true,
			seams: func(s *httptest.Server) providerSeams {
				return providerSeams{OpenAI: []OpenAIOption{WithOpenAIBaseURL(s.URL), WithOpenAIHTTPClient(s.Client())}}
			},
		},
		{
			name:         "gemini switch on",
			provider:     config.ProviderGemini,
			disableRetry: true,
			seams: func(s *httptest.Server) providerSeams {
				return providerSeams{Gemini: []GeminiOption{WithGeminiBaseURL(s.URL), WithGeminiHTTPClient(s.Client())}}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error"}}`))
			}))
			defer server.Close()

			cfg := config.Config{
				AIProvider:    tc.provider,
				AIProviderKey: "test-key",
				Providers: map[config.AIProvider]config.ProviderConfig{
					tc.provider: {Model: "test-model", MaxTokens: 32},
				},
				API: config.APIConfig{
					RetryAttempts:   1,
					RetryDelayMs:    1,
					MaxRetryDelayMs: 1,
					DisableSDKRetry: tc.disableRetry,
				},
			}
			provider, err := newProvider(cfg, newTurnTestLogger(t), tc.seams(server))
			if err != nil {
				t.Fatalf("newProvider: %v", err)
			}
			if _, err := provider.Generate(context.Background(), "review", GenerateOptions{}); err == nil {
				t.Fatalf("Generate: want error from 429 server, got nil")
			}

			got := int(requests.Load())
			if tc.wantMoreThanOne {
				if got <= 1 {
					t.Errorf("requests with SDK retry on: want > 1, got %d", got)
				}
				return
			}
			if got != 1 {
				t.Errorf("requests with DisableSDKRetry: want exactly 1, got %d", got)
			}
		})
	}
}
