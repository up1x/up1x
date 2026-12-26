package similar_test

import (
	"testing"

	"github.com/up1x/up1x/kernel/similar"
)

func TestName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text  string
		names []string
		want  string
	}{
		{"imag", []string{"env", "image", "ports"}, "image"},
		{"service", []string{"project", "services", "secrets"}, "services"},
		{"iamge", []string{"image", "name"}, "image"},
		{"Image", []string{"image"}, "image"},
		{"toko", []string{"toko-lama", "tokoo"}, "tokoo"},
		{"tidakada", []string{"toko", "gudang"}, ""},
		// Two are as close.
		{"port", []string{"sort", "fort"}, ""},
		{"port", []string{"sort", "fort", "ports"}, ""},
		{"port", []string{"port2", "port"}, "port"},
		// Any name of one letter would be close to any other.
		{"a", []string{"b"}, ""},
		{"", []string{"", "b"}, ""},
		{"image", nil, ""},
	} {
		if got := similar.Name(tc.text, tc.names); got != tc.want {
			t.Errorf("Name(%q, %q) = %q, want %q", tc.text, tc.names, got, tc.want)
		}
	}
}
