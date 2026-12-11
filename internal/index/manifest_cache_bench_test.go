package index

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func BenchmarkLoadManifest(b *testing.B) {
	store, err := NewStore(b.TempDir(), "benchns", "ws-20k", "profile-1")
	if err != nil {
		b.Fatal(err)
	}
	store.manifests = &manifestCache{budget: manifestCacheBudget}

	const (
		revision  = "rev-bench-20k"
		fileCount = 20000
	)
	segIDs := []string{"seg-base", "seg-delta-1", "seg-delta-2"}
	files := make(map[string]FileEntry, fileCount)
	segCounts := make([]Counts, len(segIDs))
	var totalCounts Counts
	var totalVectors int

	for i := range fileCount {
		rel := fmt.Sprintf("mod%03d/sub%02d/file%05d.go", i/200, (i/20)%10, i)
		segIdx := i % len(segIDs)
		chunks := 5
		fileBytes := int64(2048 + (i % 512))
		files[rel] = FileEntry{
			ContentHash:   fmt.Sprintf("%064x", i+1),
			ChunkCount:    chunks,
			SegmentID:     segIDs[segIdx],
			Bytes:         fileBytes,
			CoveredChunks: chunks,
		}
		segCounts[segIdx].Files++
		segCounts[segIdx].Chunks += chunks
		segCounts[segIdx].Bytes += fileBytes
		totalCounts.Files++
		totalCounts.Chunks += chunks
		totalCounts.Bytes += fileBytes
		totalVectors += chunks
	}

	segments := make([]SegmentRef, len(segIDs))
	for i, id := range segIDs {
		segments[i] = SegmentRef{
			ID:                   id,
			ChunksChecksum:       fmt.Sprintf("%064x", 0x1000+i),
			ChunksIndexChecksum:  fmt.Sprintf("%064x", 0x2000+i),
			VectorsChecksum:      fmt.Sprintf("%064x", 0x3000+i),
			VectorsIndexChecksum: fmt.Sprintf("%064x", 0x4000+i),
			Counts:               segCounts[i],
			VectorCount:          segCounts[i].Chunks,
		}
	}

	tombstones := make([]string, 20)
	for i := range tombstones {
		tombstones[i] = fmt.Sprintf("removed/sub%02d/old%02d.go", i/5, i)
	}

	now := time.Now().UTC()
	manifest := &Manifest{
		SchemaVersion:    ManifestSchemaV2,
		Workspace:        WorkspaceIdentity{CanonicalPath: "/tmp/bench-20k", PathKind: "unix", HostOS: "linux"},
		EngineID:         "local-hybrid",
		EngineVersion:    "stage4",
		Revision:         revision,
		PreviousRevision: "rev-bench-prev",
		PolicyHash:       "bench-policy-hash",
		ChunkerID:        "default",
		ChunkerVersion:   "8",
		ChunkerCapabilities: map[string]string{
			"go":     "ast",
			"python": "ast",
			"md":     "fallback",
		},
		LexicalEngine:  "bleve",
		LexicalVersion: "v2.5.7",
		Files:          files,
		Counts:         totalCounts,
		VectorCount:    totalVectors,
		Segments:       segments,
		Tombstones:     tombstones,
		CreatedAt:      now,
		ActivatedAt:    now,
	}

	raw := mustJSON(manifest)
	manifestPath := filepath.Join(store.root, manifestsDir, revision+".json")
	if err := os.WriteFile(manifestPath, raw, 0o600); err != nil {
		b.Fatal(err)
	}
	fileSize := int64(len(raw))

	b.Run("legacy", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(fileSize)
		b.ResetTimer()
		for range b.N {
			m, err := legacyLoadManifest(store, revision)
			if err != nil {
				b.Fatal(err)
			}
			if len(m.Files) != fileCount {
				b.Fatalf("文件数不符: %d", len(m.Files))
			}
		}
	})

	b.Run("cached", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(fileSize)
		if _, err := store.LoadManifest(revision); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for range b.N {
			m, err := store.LoadManifest(revision)
			if err != nil {
				b.Fatal(err)
			}
			if len(m.Files) != fileCount {
				b.Fatalf("文件数不符: %d", len(m.Files))
			}
		}
	})
}
