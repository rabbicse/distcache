// Catalog of the datasets the lab knows, the manifest stored next to a
// prepared dataset, and the synthetic generator.

package datasets

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
)

// Dataset describes a dataset the lab can benchmark with.
type Dataset struct {
	// Name is the dataset's name and its directory under the datasets volume.
	Name string
	// Metric is the distance the dataset's shipped ground truth uses:
	// "angular", "euclidean", or "synthetic" for the generated set.
	Metric string
	// URL is where the HDF5 source is downloaded from; empty for synthetic.
	URL string
	// SHA256 is the expected hash of the source; empty until pinned.
	SHA256 string
	// Dims is the vector dimension; 0 when chosen per run.
	Dims int
}

// ConvertScript is convert.py, the HDF5 to fvecs/ivecs converter the lab
// runs in a throwaway python:3.12-slim container: convert.py <name> <url>
// <outdir>.
//
//go:embed convert.py
var ConvertScript []byte

// Known lists the datasets the lab offers.
var Known = []Dataset{
	{Name: "glove-100-angular", Metric: "angular", Dims: 100, URL: "http://ann-benchmarks.com/glove-100-angular.hdf5"},
	{Name: "sift-128-euclidean", Metric: "euclidean", Dims: 128, URL: "http://ann-benchmarks.com/sift-128-euclidean.hdf5"},
	{Name: "synthetic", Metric: "synthetic"},
}

// Lookup returns the known dataset called name.
func Lookup(name string) (Dataset, bool) {
	for _, d := range Known {
		if d.Name == name {
			return d, true
		}
	}
	return Dataset{}, false
}

// ManifestFile is the name of the manifest inside a dataset directory.
const ManifestFile = "manifest.json"

// Manifest describes a prepared dataset directory: where it came from, its
// shape, and the truth files computed for it.
type Manifest struct {
	Name         string      `json:"name"`
	SourceURL    string      `json:"source_url"`
	SourceSHA256 string      `json:"source_sha256"`
	Dims         int         `json:"dims"`
	Base         int         `json:"base"`
	Queries      int         `json:"queries"`
	Truth        []TruthFile `json:"truth"`
}

// TruthFile describes one exact cosine ground-truth file.
type TruthFile struct {
	// File is the file name inside the dataset directory.
	File string `json:"file"`
	// N is how many base vectors (the first N) the truth covers.
	N int `json:"n"`
	// Queries is how many queries (the first ones) the file has rows for.
	Queries int `json:"queries"`
	// K is the row length: the requested depth capped at N.
	K int `json:"k"`
	// ShippedAgreement is the agreement at k=10 with the dataset's shipped
	// ground truth; set only for angular datasets over the full base.
	ShippedAgreement float64 `json:"shipped_agreement,omitempty"`
}

// TruthName is the file name of the truth over the first n base vectors at
// depth k.
func TruthName(n, k int) string {
	return fmt.Sprintf("truth-cosine-n%d-k%d.ivecs", n, k)
}

// ReadManifest reads the manifest in dir.
func ReadManifest(dir string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s: %w", filepath.Join(dir, ManifestFile), err)
	}
	return m, nil
}

// WriteManifest writes m to dir, replacing any manifest there atomically.
func WriteManifest(dir string, m Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, ManifestFile), func(f *os.File) error {
		_, err := f.Write(append(b, '\n'))
		return err
	})
}

// writeFileAtomic writes path through a temporary file in the same directory
// and renames it into place, so readers never see a partial file.
func writeFileAtomic(path string, write func(f *os.File) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := write(f); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// syntheticCentres is the number of cluster centres of the synthetic set.
const syntheticCentres = 200

// Synthetic generates the synthetic dataset: n base and queries query
// vectors of dims dimensions, each a random cluster centre plus noise.
// It is vectorbench's generator, so a seed gives the same vectors there and
// here.
//
// Copied from src/cmd/vectorbench/main.go (main and vectors), returning
// float32 slices instead of encoded blobs.
func Synthetic(seed uint64, n, dims, queries int) (base, query [][]float32) {
	r := rand.New(rand.NewPCG(seed, seed))
	centres := make([][]float64, syntheticCentres)
	for i := range centres {
		centres[i] = make([]float64, dims)
		for j := range centres[i] {
			centres[i][j] = r.NormFloat64()
		}
	}
	base = syntheticVectors(r, centres, n)
	query = syntheticVectors(r, centres, queries)
	return base, query
}

// syntheticVectors returns n vectors, each a random centre plus noise.
//
// Copied from vectors in src/cmd/vectorbench/main.go.
func syntheticVectors(r *rand.Rand, centres [][]float64, n int) [][]float32 {
	out := make([][]float32, n)
	for i := range out {
		c := centres[r.IntN(len(centres))]
		v := make([]float32, len(c))
		for j, x := range c {
			v[j] = float32(x + 0.6*r.NormFloat64())
		}
		out[i] = v
	}
	return out
}
