package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
)

// Manifest pins every input of one verification or review: the code (by
// commit and tree), the submodules, the external test inputs (by content
// hash), the task specification and the acceptance policy. SnapshotID is
// the hash of its canonical encoding, so any input change gives a new id
// and evidence recorded for the old id never approves the new one.
//
// It holds no credentials and no environment dump.
type Manifest struct {
	SchemaVersion   int         `json:"schema_version"`
	RepoIdentity    string      `json:"repo_identity"`
	BaseCommit      string      `json:"base_commit"`
	CandidateCommit string      `json:"candidate_commit"`
	CandidateTree   string      `json:"candidate_tree"`
	Submodules      []Submodule `json:"submodules,omitempty"`
	Inputs          []Input     `json:"inputs,omitempty"`
	TaskSpecSHA256  string      `json:"task_spec_sha256"`
	PolicySHA256    string      `json:"policy_sha256"`
	ContextSHA256   string      `json:"context_sha256,omitempty"`
	Platform        string      `json:"platform"`
}

// Input is one file outside the code tree that a check or review depends on
// (a reproducer script, a fixture, a test patch).
type Input struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// ID is the snapshot id: sha256 of the canonical JSON.
func (m Manifest) ID() (string, error) {
	sort.Slice(m.Submodules, func(i, j int) bool { return m.Submodules[i].Path < m.Submodules[j].Path })
	sort.Slice(m.Inputs, func(i, j int) bool { return m.Inputs[i].Name < m.Inputs[j].Name })
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("encoding snapshot manifest: %w", err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// FileSHA256 hashes one file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// BytesSHA256 hashes a byte slice.
func BytesSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// BuildManifest reads the code facts of candidate from repo and pins the
// given inputs.
func BuildManifest(ctx context.Context, repo, repoIdentity, base, candidate, taskSpecSHA, policySHA string, inputs []Input) (Manifest, error) {
	tree, err := TreeOf(ctx, repo, candidate)
	if err != nil {
		return Manifest{}, err
	}
	subs, err := Submodules(ctx, repo, candidate)
	if err != nil {
		return Manifest{}, err
	}
	pinned := make([]Input, 0, len(inputs))
	for _, in := range inputs {
		sum, err := FileSHA256(in.Path)
		if err != nil {
			return Manifest{}, fmt.Errorf("hashing input %s: %w", in.Name, err)
		}
		in.SHA256 = sum
		pinned = append(pinned, in)
	}
	return Manifest{
		SchemaVersion:   1,
		RepoIdentity:    repoIdentity,
		BaseCommit:      base,
		CandidateCommit: candidate,
		CandidateTree:   tree,
		Submodules:      subs,
		Inputs:          pinned,
		TaskSpecSHA256:  taskSpecSHA,
		PolicySHA256:    policySHA,
		Platform:        runtime.GOOS + "/" + runtime.GOARCH,
	}, nil
}

// VerifyInputs re-hashes the pinned inputs and returns the first that
// changed, or "" when all still match.
func (m Manifest) VerifyInputs() string {
	for _, in := range m.Inputs {
		if sum, err := FileSHA256(in.Path); err != nil || sum != in.SHA256 {
			return in.Name
		}
	}
	return ""
}
