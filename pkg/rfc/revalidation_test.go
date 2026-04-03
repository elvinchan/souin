package rfc

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestParseRequest(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("If-None-Match", `"a", W/"b"`)
	req.Header.Set("If-Modified-Since", "Wed, 01 Jan 2025 12:00:00 GMT")
	req.Header.Set("If-Unmodified-Since", "Thu, 02 Jan 2025 12:00:00 GMT")

	validator := ParseRequest(req)

	if !validator.IfNoneMatchPresent {
		t.Fatal("expected If-None-Match to be present")
	}
	if !reflect.DeepEqual(validator.RequestETags, []string{`"a"`, `W/"b"`}) {
		t.Fatalf("unexpected RequestETags %#v", validator.RequestETags)
	}
	if !reflect.DeepEqual(validator.IfNoneMatch, []string{`"a"`, `W/"b"`}) {
		t.Fatalf("unexpected IfNoneMatch %#v", validator.IfNoneMatch)
	}
	if !validator.IfModifiedSincePresent || !validator.IfUnmodifiedSincePresent || !validator.NeedRevalidation {
		t.Fatal("expected time-based validators to trigger revalidation")
	}
	if validator.IfModifiedSince.IsZero() || validator.IfUnmodifiedSince.IsZero() {
		t.Fatal("expected parsed times")
	}
}

func TestSaveStripAndRestoreClientConditions(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("If-Modified-Since", "Wed, 01 Jan 2025 12:00:00 GMT")
	req.Header.Set("If-None-Match", `"client-a", "client-b"`)
	req.Header.Set("If-Unmodified-Since", "Thu, 02 Jan 2025 12:00:00 GMT")
	req.Header.Set("If-Match", `"match-a", "match-b"`)
	req.Header.Set("Range", "bytes=0-4")
	req.Header.Set("If-Range", `"range-tag"`)

	cachedHeader := http.Header{
	}
	cachedHeader.Set("ETag", `"cache-etag"`)

	saved := SaveAndStripClientConditions(req, cachedHeader)

	if !reflect.DeepEqual(saved.IfNoneMatch, []string{`"client-a"`, `"client-b"`}) {
		t.Fatalf("unexpected saved IfNoneMatch %#v", saved.IfNoneMatch)
	}
	if !reflect.DeepEqual(saved.IfMatch, []string{`"match-a"`, `"match-b"`}) {
		t.Fatalf("unexpected saved IfMatch %#v", saved.IfMatch)
	}
	if saved.Range != "bytes=0-4" || saved.IfRange != `"range-tag"` {
		t.Fatalf("unexpected saved range headers %#v", saved)
	}
	if got := req.Header.Get("If-None-Match"); got != `"cache-etag"` {
		t.Fatalf("expected cache etag, got %q", got)
	}
	if req.Header.Get("If-Modified-Since") != "" || req.Header.Get("If-Match") != "" || req.Header.Get("If-Unmodified-Since") != "" {
		t.Fatal("expected client condition headers to be stripped from upstream request")
	}

	RestoreClientConditions(req, saved)

	if got := req.Header.Values("If-None-Match"); !reflect.DeepEqual(got, []string{`"client-a"`, `"client-b"`}) {
		t.Fatalf("unexpected restored If-None-Match %#v", got)
	}
	if got := req.Header.Values("If-Match"); !reflect.DeepEqual(got, []string{`"match-a"`, `"match-b"`}) {
		t.Fatalf("unexpected restored If-Match %#v", got)
	}
	if got := req.Header.Get("If-Modified-Since"); got != "Wed, 01 Jan 2025 12:00:00 GMT" {
		t.Fatalf("unexpected restored If-Modified-Since %q", got)
	}
	if got := req.Header.Get("If-Unmodified-Since"); got != "Thu, 02 Jan 2025 12:00:00 GMT" {
		t.Fatalf("unexpected restored If-Unmodified-Since %q", got)
	}
}

func TestSaveAndStripClientConditionsUsesLastModifiedFallback(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	cachedHeader := http.Header{
		"Last-Modified": []string{"Wed, 01 Jan 2025 12:00:00 GMT"},
	}

	SaveAndStripClientConditions(req, cachedHeader)

	if got := req.Header.Get("If-Modified-Since"); got != "Wed, 01 Jan 2025 12:00:00 GMT" {
		t.Fatalf("unexpected If-Modified-Since %q", got)
	}
	if got := req.Header.Get("If-None-Match"); got != "" {
		t.Fatalf("expected no If-None-Match, got %q", got)
	}
}

func TestEvaluateClientConditions(t *testing.T) {
	responseHeader := http.Header{
	}
	responseHeader.Set("ETag", `"etag"`)
	responseHeader.Set("Last-Modified", "Wed, 01 Jan 2025 12:00:00 GMT")

	tests := []struct {
		name     string
		method   string
		saved    ClientConditionalHeaders
		expected ClientConditionDecision
	}{
		{
			name:     "if-match-miss",
			method:   http.MethodGet,
			saved:    ClientConditionalHeaders{IfMatch: []string{`"other"`}},
			expected: ClientConditionPreconditionFailed,
		},
		{
			name:     "if-match-hit",
			method:   http.MethodGet,
			saved:    ClientConditionalHeaders{IfMatch: []string{`"etag"`}},
			expected: ClientConditionNoAction,
		},
		{
			name:     "if-unmodified-since-miss",
			method:   http.MethodGet,
			saved:    ClientConditionalHeaders{IfUnmodifiedSince: "Tue, 31 Dec 2024 12:00:00 GMT"},
			expected: ClientConditionPreconditionFailed,
		},
		{
			name:     "if-none-match-get",
			method:   http.MethodGet,
			saved:    ClientConditionalHeaders{IfNoneMatch: []string{`W/"etag"`}},
			expected: ClientConditionNotModified,
		},
		{
			name:     "if-none-match-non-safe-method",
			method:   http.MethodPut,
			saved:    ClientConditionalHeaders{IfNoneMatch: []string{`"etag"`}},
			expected: ClientConditionPreconditionFailed,
		},
		{
			name:     "if-modified-since-hit",
			method:   http.MethodGet,
			saved:    ClientConditionalHeaders{IfModifiedSince: "Thu, 02 Jan 2025 12:00:00 GMT"},
			expected: ClientConditionNotModified,
		},
		{
			name:     "if-none-match-precedes-if-modified-since",
			method:   http.MethodGet,
			saved:    ClientConditionalHeaders{IfNoneMatch: []string{`"other"`}, IfModifiedSince: "Thu, 02 Jan 2025 12:00:00 GMT"},
			expected: ClientConditionNoAction,
		},
		{
			name:     "range-request-no-proxy-synthesis",
			method:   http.MethodGet,
			saved:    ClientConditionalHeaders{IfNoneMatch: []string{`"etag"`}, Range: "bytes=0-4"},
			expected: ClientConditionNoAction,
		},
		{
			name:     "head-request-uses-not-modified",
			method:   http.MethodHead,
			saved:    ClientConditionalHeaders{IfNoneMatch: []string{`"etag"`}},
			expected: ClientConditionNotModified,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EvaluateClientConditions(tt.saved, responseHeader, tt.method); got != tt.expected {
				t.Fatalf("expected %v, got %v", tt.expected, got)
			}
		})
	}
}

func TestEvaluateClientConditionsInvalidDateIgnored(t *testing.T) {
	responseHeader := http.Header{
	}
	responseHeader.Set("Last-Modified", time.Now().UTC().Format(time.RFC1123))

	got := EvaluateClientConditions(
		ClientConditionalHeaders{IfModifiedSince: "not-a-date"},
		responseHeader,
		http.MethodGet,
	)
	if got != ClientConditionNoAction {
		t.Fatalf("expected no action, got %v", got)
	}
}
