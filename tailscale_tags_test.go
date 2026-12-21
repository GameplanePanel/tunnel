package main

import (
	"testing"
)

func TestParseTailscaleTags(t *testing.T) {
	tests := []struct {
		name    string
		tagsStr string
		want    []string
		wantErr bool
	}{
		{name: "whitespace and blank entries trimmed and dropped", tagsStr: " tag:a , tag:b,, ", want: []string{"tag:a", "tag:b"}},
		{name: "single tag", tagsStr: "tag:gameplane", want: []string{"tag:gameplane"}},
		{name: "bare name gets tag: prefix", tagsStr: "eng, tag:ops-2", want: []string{"tag:eng", "tag:ops-2"}},
		{name: "empty string", tagsStr: "", want: nil},
		{name: "only commas and whitespace", tagsStr: " , ,, ", want: nil},
		{name: "empty name", tagsStr: "tag:", wantErr: true},
		{name: "name starts with digit", tagsStr: "tag:1abc", wantErr: true},
		{name: "inner space", tagsStr: "tag:a b", wantErr: true},
		{name: "other prefix", tagsStr: "user:bob", wantErr: true},
		{name: "flag-like value", tagsStr: "tag:a,--reset", wantErr: true},
		{name: "shell metacharacter", tagsStr: "tag:a;rm", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseTailscaleTags(tt.tagsStr)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseTailscaleTags(%q) error = %v, wantErr %v", tt.tagsStr, err, tt.wantErr)
			}
			if !equalArgs(got, tt.want) || (got == nil) != (tt.want == nil) {
				t.Errorf("parseTailscaleTags(%q) = %#v, want %#v", tt.tagsStr, got, tt.want)
			}
		})
	}
}

// TestParseTailscaleTagsDeduplicate asserts that duplicate tags are skipped.
func TestParseTailscaleTagsDeduplicate(t *testing.T) {
	tags, err := parseTailscaleTags("a,tag:a,b")
	if err != nil {
		t.Fatalf("parseTailscaleTags() error = %v", err)
	}
	if len(tags) != 2 || tags[0] != "tag:a" || tags[1] != "tag:b" {
		t.Errorf("parseTailscaleTags(\"a,tag:a,b\") = %v, want [tag:a tag:b]", tags)
	}
}
