package loglevel

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestDynamicPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "levels.json")
	if read(path) != defaults {
		t.Fatal("missing policy must not enable verbose logging")
	}
	defer mask.Store(defaults)
	for _, tc := range []struct {
		raw  string
		want uint32
	}{
		{`{"levels":["DEBUG","INFO"]}`, debugLevel | infoLevel},
		{`{"levels":["ERROR"]}`, errLevel},
		{`{"levels":["DEBUG","DEBUG"]}`, defaults},
		{`{"levels":["DEBUG","UNKNOWN"]}`, defaults},
		{`{"levels":[]}`, defaults},
		{`{"levels":["DEBUG"`, defaults},
	} {
		if err := os.WriteFile(path, []byte(tc.raw), 0644); err != nil {
			t.Fatal(err)
		}
		mask.Store(read(path))
		if mask.Load() != tc.want {
			t.Fatalf("got %d for %s", mask.Load(), tc.raw)
		}
		for _, name := range []string{"DEBUG", "INFO", "ERROR", "WARNING"} {
			var out bytes.Buffer
			line := []byte(name + " measurement")
			n, err := (filtered{&out}).Write(line)
			if err != nil || n != len(line) || (out.Len() > 0) != Enabled(name) {
				t.Fatalf("unexpected %s output under %s", name, tc.raw)
			}
		}
	}
}
