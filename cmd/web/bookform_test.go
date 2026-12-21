package main

import (
	"reflect"
	"testing"

	"github.com/jesarx/pirateca/internal/store"
)

func TestFoldKey(t *testing.T) {
	for in, want := range map[string]string{
		"García  Márquez ": "garcia marquez",
		"FILOSOFÍA":        "filosofia",
		"Ñuñoa":            "nunoa",
		"Ediciones Era":    "ediciones era",
	} {
		if got := foldKey(in); got != want {
			t.Errorf("foldKey(%q) = %q, se esperaba %q", in, got, want)
		}
	}
}

func TestCanonicalTags(t *testing.T) {
	existing := []store.Tag{{Name: "filosofía", Books: 40}, {Name: "filosofia", Books: 2}, {Name: "historia", Books: 10}}
	got := canonicalTags([]string{"filosofia", "Historia", "novela", "filosofía"}, existing)
	want := []string{"filosofía", "historia", "novela"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("canonicalTags = %v, se esperaba %v", got, want)
	}
}
