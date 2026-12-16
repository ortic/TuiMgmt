package tasks

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLoadEnv(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".env")
	if got, err := loadEnv(f, []string{"A=1"}); err != nil || !slices.Equal(got, []string{"A=1"}) {
		t.Errorf("no file: %v %v", got, err)
	}
	os.WriteFile(f, []byte("# x\nNAME=My Shop\nURL=https://h/x?a=1&b=2\nPW=pa$$w`id`\nMSG=it's\nA=2\n"), 0o600)
	got, err := loadEnv(f, []string{"A=1", "B=1"})
	want := []string{"A=2", "B=1", "NAME=My Shop", "URL=https://h/x?a=1&b=2", "PW=pa$$w`id`", "MSG=it's"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%q %v", got, err)
	}
}

func TestPHPRe(t *testing.T) {
	for c, want := range map[string]bool{"php8.6 x": true, "cd a && /usr/bin/php8.6 x": true, "x $(php8.6)": true,
		"php8.60 x": false, "/opt/php8.6 x": false, "php8x6 x": false, "cat php8.6.log": false} {
		if phpRe("8.6").MatchString(c) != want {
			t.Errorf("%s: want %v", c, want)
		}
	}
}
