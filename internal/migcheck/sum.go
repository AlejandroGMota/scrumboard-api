package migcheck

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

// SumFile returns the text of atlas.sum for these migrations, byte for byte
// what `atlas migrate hash` writes (ariga.io/atlas sql/migrate/dir.go,
// NewHashFile and HashFile.MarshalText, v0.37.0):
//
//   - one running SHA-256 over every file in name order, fed the file name
//     and then its contents; each file's line holds the running hash so far,
//     so editing an old file changes every line after it;
//   - the first line hashes the names and per-file hashes together.
//
// Atlas also skips files carrying an "atlas:sum ignore" directive; this
// repository has none, and SumFile rejects one rather than guess.
func SumFile(migs []Migration) (string, error) {
	sorted := append([]Migration(nil), migs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	running := sha256.New()
	total := sha256.New()
	var lines strings.Builder
	for _, m := range sorted {
		if strings.Contains(m.Body, "atlas:sum") {
			return "", fmt.Errorf("%s has an atlas:sum directive, which this check does not support", m.Name)
		}
		running.Write([]byte(m.Name))
		running.Write([]byte(m.Body))
		h := base64.StdEncoding.EncodeToString(running.Sum(nil))
		total.Write([]byte(m.Name))
		total.Write([]byte(h))
		fmt.Fprintf(&lines, "%s h1:%s\n", m.Name, h)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(total.Sum(nil)) + "\n" + lines.String(), nil
}

// CheckSum compares atlas.sum with the files. It names the first file whose
// line differs, which is the file that was added, edited or removed without
// running `make migrate-hash`.
func CheckSum(sumText string, migs []Migration) error {
	want, err := SumFile(migs)
	if err != nil {
		return err
	}
	if want == sumText {
		return nil
	}
	got := strings.Split(strings.TrimRight(sumText, "\n"), "\n")
	exp := strings.Split(strings.TrimRight(want, "\n"), "\n")
	for i := 1; i < len(exp) || i < len(got); i++ {
		switch {
		case i >= len(got):
			return fmt.Errorf("atlas.sum is missing %q: run make migrate-hash", strings.Fields(exp[i])[0])
		case i >= len(exp):
			return fmt.Errorf("atlas.sum lists %q, which is not in migrations/", strings.Fields(got[i])[0])
		case got[i] != exp[i]:
			return fmt.Errorf("atlas.sum does not match %q (edited after it was hashed, or a file before it was): run make migrate-hash, and never edit a migration that has already reached production", strings.Fields(exp[i])[0])
		}
	}
	return fmt.Errorf("atlas.sum's first line does not match the files: run make migrate-hash")
}
