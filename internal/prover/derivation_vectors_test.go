package prover

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// derivationVectorsDirEnv names a directory holding taiko-mono's testdata/derivation_vectors
// files at the revision pinned by derivation-vectors.ref.
const derivationVectorsDirEnv = "GAIKO2_DERIVATION_VECTORS_DIR"

type namedDerivationVector interface {
	vectorName() string
}

// loadDerivationCorpus strictly decodes one shared corpus file. Outside CI an unset directory
// skips the test; in CI it fails, so a missing download cannot pass as an empty run.
func loadDerivationCorpus[T namedDerivationVector](t *testing.T, file string, wantCases int) []T {
	t.Helper()
	dir := os.Getenv(derivationVectorsDirEnv)
	if dir == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s must be set in CI; see testdata/README.md", derivationVectorsDirEnv)
		}
		t.Skipf("set %s to run shared derivation vectors; see testdata/README.md", derivationVectorsDirEnv)
	}
	return readDerivationCorpus[T](t, filepath.Join(dir, file), wantCases)
}

func readDerivationCorpus[T namedDerivationVector](t *testing.T, file string, wantCases int) []T {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}

	var corpus struct {
		SchemaVersion int `json:"schema_version"`
		Cases         []T `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&corpus); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		t.Fatalf("%s has trailing data: %v", file, err)
	}
	if corpus.SchemaVersion != 1 {
		t.Fatalf("%s schema version %d, want 1", file, corpus.SchemaVersion)
	}
	if len(corpus.Cases) == 0 {
		t.Fatalf("%s has no cases", file)
	}
	if wantCases > 0 && len(corpus.Cases) != wantCases {
		t.Fatalf("%s case count %d, want %d", file, len(corpus.Cases), wantCases)
	}
	seen := make(map[string]bool, len(corpus.Cases))
	for _, vector := range corpus.Cases {
		name := vector.vectorName()
		if name == "" || seen[name] {
			t.Fatalf("%s has an empty or duplicate case name %q", file, name)
		}
		seen[name] = true
	}
	return corpus.Cases
}

// TestSeededDerivationVectors replays a corpus emitted by taiko-mono's nightly Lean runner.
func TestSeededDerivationVectors(t *testing.T) {
	path := os.Getenv("TAIKO_DERIVATION_FUZZ_CORPUS")
	if path == "" {
		t.Skip("set TAIKO_DERIVATION_FUZZ_CORPUS to the emitted expected.json")
	}
	runBoundaryVectors(t, readDerivationCorpus[boundaryCase](t, path, 0))
}
