package loader

import (
	"reflect"
	"testing"

	"fast-https/config/internal/model"
)

func TestNormalizeMethodsDeduplicatesAndPreservesOrder(t *testing.T) {
	got := normalizeMethods([]string{"get", " POST ", "GET", "", "put", "post", "DELETE"})
	want := []string{"GET", "POST", "PUT", "DELETE"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeMethods = %v, want %v", got, want)
	}
}

func TestParseZipNormalizesCaseAndWhitespace(t *testing.T) {
	cases := []struct {
		in   []string
		want uint16
	}{
		{[]string{"GZIP"}, model.ZIP_GZIP},
		{[]string{" Br "}, model.ZIP_BR},
		{[]string{" BR ", "gzip"}, model.ZIP_GZIP_BR},
		{[]string{"gzip", "GZIP"}, model.ZIP_GZIP},
		{[]string{"gzip", "deflate"}, model.ZIP_NONE},
	}
	for _, tc := range cases {
		if got := parseZip(tc.in); got != tc.want {
			t.Fatalf("parseZip(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
