package schema

import (
	"strings"
	"testing"
)

func TestFlexStringRejectsFractionalNumbers(t *testing.T) {
	var valid struct {
		Listen FlexList `json:"listen"`
	}
	if err := Unmarshal([]byte(`{"listen": [80, "443 ssl h2"]}`), &valid); err != nil {
		t.Fatalf("valid listen should unmarshal: %v", err)
	}
	if len(valid.Listen) != 2 || valid.Listen[0] != "80" || valid.Listen[1] != "443 ssl h2" {
		t.Fatalf("got %v", valid.Listen)
	}

	for _, raw := range []string{
		`{"listen": 80.5}`,
		`{"listen": [80, 443.1]}`,
		`{"listen": 80.0}`,
	} {
		var dst struct {
			Listen FlexList `json:"listen"`
		}
		err := Unmarshal([]byte(raw), &dst)
		if err == nil || !strings.Contains(err.Error(), "integer") {
			t.Fatalf("Unmarshal(%s) err = %v, want integer error", raw, err)
		}
	}
}
