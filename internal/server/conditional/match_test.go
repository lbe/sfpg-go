package conditional

import (
	"testing"
)

func TestMatchesETag(t *testing.T) {
	tests := []struct {
		name        string
		ifNoneMatch string
		etag        string
		want        bool
	}{
		{
			name:        "exact match",
			ifNoneMatch: `"abc123"`,
			etag:        `"abc123"`,
			want:        true,
		},
		{
			name:        "no match",
			ifNoneMatch: `"abc123"`,
			etag:        `"xyz789"`,
			want:        false,
		},
		{
			name:        "wildcard matches any",
			ifNoneMatch: "*",
			etag:        `"abc123"`,
			want:        true,
		},
		{
			name:        "multiple values - first matches",
			ifNoneMatch: `"abc123", "def456", "ghi789"`,
			etag:        `"abc123"`,
			want:        true,
		},
		{
			name:        "multiple values - middle matches",
			ifNoneMatch: `"abc123", "def456", "ghi789"`,
			etag:        `"def456"`,
			want:        true,
		},
		{
			name:        "multiple values - last matches",
			ifNoneMatch: `"abc123", "def456", "ghi789"`,
			etag:        `"ghi789"`,
			want:        true,
		},
		{
			name:        "multiple values - no match",
			ifNoneMatch: `"abc123", "def456", "ghi789"`,
			etag:        `"xyz999"`,
			want:        false,
		},
		{
			name:        "weak ETag matches strong",
			ifNoneMatch: `"abc123"`,
			etag:        `W/"abc123"`,
			want:        true,
		},
		{
			name:        "strong ETag matches weak",
			ifNoneMatch: `W/"abc123"`,
			etag:        `"abc123"`,
			want:        true,
		},
		{
			name:        "both weak",
			ifNoneMatch: `W/"abc123"`,
			etag:        `W/"abc123"`,
			want:        true,
		},
		{
			name:        "weak different value",
			ifNoneMatch: `W/"abc123"`,
			etag:        `W/"def456"`,
			want:        false,
		},
		{
			name:        "empty If-None-Match",
			ifNoneMatch: "",
			etag:        `"abc123"`,
			want:        false,
		},
		{
			name:        "whitespace handling",
			ifNoneMatch: ` "abc123", "def456" `,
			etag:        `"abc123"`,
			want:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MatchesETag(tt.ifNoneMatch, tt.etag)
			if got != tt.want {
				t.Errorf("MatchesETag(%q, %q) = %v, want %v", tt.ifNoneMatch, tt.etag, got, tt.want)
			}
		})
	}
}

func TestMatchesETag_EdgeCases(t *testing.T) {
	tests := []struct {
		name        string
		ifNoneMatch string
		etag        string
		want        bool
	}{
		{
			name:        "empty both",
			ifNoneMatch: "",
			etag:        "",
			want:        false,
		},
		{
			name:        "empty ETag with value",
			ifNoneMatch: `"abc"`,
			etag:        "",
			want:        false,
		},
		{
			name:        "quoted empty string",
			ifNoneMatch: `""`,
			etag:        `""`,
			want:        true,
		},
		{
			name:        "case sensitivity - should match",
			ifNoneMatch: `"ABC123"`,
			etag:        `"ABC123"`,
			want:        true,
		},
		{
			name:        "case sensitivity - should not match",
			ifNoneMatch: `"abc123"`,
			etag:        `"ABC123"`,
			want:        false,
		},
		{
			name:        "trailing comma",
			ifNoneMatch: `"abc123", `,
			etag:        `"abc123"`,
			want:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MatchesETag(tt.ifNoneMatch, tt.etag)
			if got != tt.want {
				t.Errorf("MatchesETag(%q, %q) = %v, want %v", tt.ifNoneMatch, tt.etag, got, tt.want)
			}
		})
	}
}

func TestMatchesETag_ComplexHeader(t *testing.T) {
	// Real-world HTTP header with quality values
	header := `W/"abc123", W/"def456", "ghi789"`
	etag := `"ghi789"`

	if !MatchesETag(header, etag) {
		t.Error("Expected match in complex header")
	}

	// Test with weak ETag matching weak
	etag = `W/"def456"`
	if !MatchesETag(header, etag) {
		t.Error("Expected weak match in complex header")
	}

	// Test no match
	etag = `"xyz999"`
	if MatchesETag(header, etag) {
		t.Error("Expected no match in complex header")
	}
}

// TestMatchesETag_WhitespaceVariants verifies that whitespace around list
// separators is ignored.
func TestMatchesETag_WhitespaceVariants(t *testing.T) {
	tests := []struct {
		name        string
		ifNoneMatch string
		etag        string
		want        bool
	}{
		{
			name:        "spaces around comma",
			ifNoneMatch: `"abc" , "def"`,
			etag:        `"def"`,
			want:        true,
		},
		{
			name:        "tabs around comma",
			ifNoneMatch: "\"abc\"\t,\t\"def\"",
			etag:        `"def"`,
			want:        true,
		},
		{
			name:        "newlines around comma",
			ifNoneMatch: "\"abc\"\n,\n\"def\"",
			etag:        `"def"`,
			want:        true,
		},
		{
			name:        "leading/trailing whitespace",
			ifNoneMatch: `  "abc", "def"  `,
			etag:        `"abc"`,
			want:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MatchesETag(tt.ifNoneMatch, tt.etag)
			if got != tt.want {
				t.Errorf("MatchesETag(%q, %q) = %v, want %v", tt.ifNoneMatch, tt.etag, got, tt.want)
			}
		})
	}
}
