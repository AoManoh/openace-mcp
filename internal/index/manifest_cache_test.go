package index

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// legacyLoadManifest 与 legacyDecodeJSONFile 是基线 LoadManifest、decodeJSONFile
// 函数体的原样副本，用作返回值与错误对照。
func legacyLoadManifest(s *Store, revision string) (*Manifest, error) {
	var manifest Manifest
	if err := legacyDecodeJSONFile(filepath.Join(s.root, manifestsDir, revision+".json"), &manifest); err != nil {
		return nil, err
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	manifest.Normalize()
	return &manifest, nil
}

func legacyDecodeJSONFile(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func manifestFilePath(store *Store, revision string) string {
	return filepath.Join(store.root, manifestsDir, revision+".json")
}

func writeRawManifest(t *testing.T, store *Store, revision string, raw []byte) string {
	t.Helper()
	path := manifestFilePath(store, revision)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("写入 manifest %s 失败: %v", revision, err)
	}
	return path
}

func generate2000FilesV2JSON(revision string) []byte {
	files := make(map[string]FileEntry, 2000)
	for i := range 2000 {
		rel := fmt.Sprintf("pkg%02d/sub%02d/file%04d.go", i/200, (i/20)%10, i)
		seg := "seg-base"
		if i%3 == 0 {
			seg = "seg-delta"
		}
		files[rel] = FileEntry{
			ContentHash:    fmt.Sprintf("%064x", i+1),
			ChunkCount:     3,
			SegmentID:      seg,
			Bytes:          int64(100 + i),
			CoveredChunks:  2,
			RejectedChunks: i % 2,
		}
	}
	now := time.Date(2026, 12, 11, 10, 0, 0, 123456789, time.UTC)
	return mustJSON(&Manifest{
		SchemaVersion:    ManifestSchemaV2,
		Workspace:        WorkspaceIdentity{CanonicalPath: "/tmp/ws-2000", PathKind: "unix", HostOS: "linux"},
		EngineID:         "local-hybrid",
		EngineVersion:    "stage4",
		Revision:         revision,
		PreviousRevision: "rev-prev",
		ChunkerID:        "default",
		ChunkerVersion:   "8",
		ChunkerCapabilities: map[string]string{
			"go":     "ast",
			"python": "fallback",
		},
		LexicalEngine:  "bleve",
		LexicalVersion: "v2.5.7",
		Files:          files,
		Counts:         Counts{Files: 2000, Chunks: 6000, Bytes: 2199000},
		Segments: []SegmentRef{
			{ID: "seg-base", ChunksChecksum: "sum-base", Counts: Counts{Files: 1333, Chunks: 3999, Bytes: 1400000}},
			{ID: "seg-delta", ChunksChecksum: "sum-delta", Counts: Counts{Files: 667, Chunks: 2001, Bytes: 799000}},
		},
		Tombstones:  []string{"deleted/a.go", "deleted/b.go"},
		CreatedAt:   now,
		ActivatedAt: now.Add(time.Second),
	})
}

type validManifestCorpus struct {
	name     string
	revision string
	raw      []byte
}

func validManifestCorpora() []validManifestCorpus {
	return []validManifestCorpus{
		{
			name:     "v1_minimal_normalized",
			revision: "rev-v1-min",
			raw: []byte(`{
				"schema_version": 1,
				"revision": "rev-v1-min",
				"segment_id": "seg-v1-min",
				"chunks_checksum": "chk-v1-min",
				"files": {
					"a.go": {"content_hash": "ha", "chunk_count": 2},
					"b.go": {"content_hash": "hb", "chunk_count": 1}
				},
				"counts": {"files": 2, "chunks": 3, "bytes": 120}
			}`),
		},
		{
			name:     "v1_with_vectors",
			revision: "rev-v1-vec",
			raw: []byte(`{
				"schema_version": 1,
				"revision": "rev-v1-vec",
				"segment_id": "seg-v1-vec",
				"chunks_checksum": "chk-v1-vec",
				"vectors_checksum": "vchk-1",
				"vectors_index_checksum": "vichk-1",
				"vector_count": 5,
				"files": {
					"vec.go": {"content_hash": "hv", "chunk_count": 5}
				},
				"counts": {"files": 1, "chunks": 5, "bytes": 300}
			}`),
		},
		{
			name:     "v2_two_segments_tombstones_caps",
			revision: "rev-v2-full",
			raw: []byte(`{
				"schema_version": 2,
				"workspace": {"canonical_path": "/ws/demo", "path_kind": "unix", "host_os": "linux"},
				"engine_id": "local-hybrid",
				"engine_version": "stage4",
				"revision": "rev-v2-full",
				"previous_revision": "rev-v2-prev",
				"policy_hash": "pol-1",
				"chunker_id": "default",
				"chunker_version": "8",
				"chunker_capabilities": {"go": "ast", "txt": "fallback"},
				"lexical_engine": "bleve",
				"lexical_version": "v2.5.7",
				"files": {
					"keep.go": {"content_hash": "hk", "chunk_count": 2, "segment_id": "seg-1"},
					"mod.go": {"content_hash": "hm", "chunk_count": 1, "segment_id": "seg-2"}
				},
				"counts": {"files": 2, "chunks": 3, "bytes": 90},
				"segments": [
					{"id": "seg-1", "chunks_checksum": "c1", "counts": {"files": 1, "chunks": 2, "bytes": 60}},
					{"id": "seg-2", "chunks_checksum": "c2", "counts": {"files": 1, "chunks": 1, "bytes": 30}}
				],
				"tombstones": ["old.go", "gone.go"],
				"created_at": "2026-12-11T01:02:03Z",
				"activated_at": "2026-12-11T01:02:04Z"
			}`),
		},
		{
			name:     "v2_omitted_containers",
			revision: "rev-v2-omit",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-omit",
				"segments": [{"id": "seg-omit", "chunks_checksum": "c-omit"}]
			}`),
		},
		{
			name:     "v2_null_containers",
			revision: "rev-v2-null",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-null",
				"files": null,
				"tombstones": null,
				"chunker_capabilities": null,
				"segments": [{"id": "seg-null", "chunks_checksum": "c-null"}]
			}`),
		},
		{
			name:     "v2_empty_containers",
			revision: "rev-v2-empty",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-empty",
				"files": {},
				"tombstones": [],
				"chunker_capabilities": {},
				"segments": [{"id": "seg-empty", "chunks_checksum": "c-empty"}]
			}`),
		},
		{
			name:     "v2_semantic_migration_and_rejected",
			revision: "rev-v2-sem",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-sem",
				"embedding_provider": "demo",
				"embedding_model": "m1",
				"embedding_dimension": 256,
				"embedding_dtype": "float32",
				"embedding_profile_hash": "ph1",
				"vector_count": 4,
				"rejected_count": 2,
				"semantic_migration_block": "迁移暂停原因",
				"files": {
					"s.go": {
						"content_hash": "hs",
						"chunk_count": 6,
						"segment_id": "seg-sem",
						"bytes": 512,
						"covered_chunks": 4,
						"rejected_chunks": 2
					}
				},
				"counts": {"files": 1, "chunks": 6, "bytes": 512},
				"segments": [{"id": "seg-sem", "chunks_checksum": "c-sem", "vectors_checksum": "v-sem", "vectors_index_checksum": "vi-sem", "vector_count": 4, "counts": {"files": 1, "chunks": 6, "bytes": 512}}]
			}`),
		},
		{
			name:     "v2_unknown_extra_fields",
			revision: "rev-v2-extra",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-extra",
				"unknown_top_level": {"nested": [1, 2, 3]},
				"files": {
					"x.go": {"content_hash": "hx", "chunk_count": 1, "segment_id": "seg-x", "unknown_file_field": "ignored"}
				},
				"segments": [{"id": "seg-x", "chunks_checksum": "c-x"}]
			}`),
		},
		{
			name:     "v2_utc_z_nanoseconds",
			revision: "rev-v2-z-ns",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-z-ns",
				"segments": [{"id": "seg-z", "chunks_checksum": "c-z"}],
				"created_at": "2026-12-11T08:09:10.987654321Z",
				"activated_at": "2026-12-11T08:09:11.000000123Z"
			}`),
		},
		{
			name:     "v2_omitted_times",
			revision: "rev-v2-notime",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-notime",
				"segments": [{"id": "seg-nt", "chunks_checksum": "c-nt"}]
			}`),
		},
		{
			name:     "v2_mixed_utc_and_offset_time",
			revision: "rev-v2-offset",
			raw: []byte(`{
				"schema_version": 2,
				"revision": "rev-v2-offset",
				"segments": [{"id": "seg-off", "chunks_checksum": "c-off"}],
				"created_at": "2026-12-11T08:09:10Z",
				"activated_at": "2026-12-11T13:39:10+05:30"
			}`),
		},
		{
			name:     "v2_generated_2000_files",
			revision: "rev-v2-2000",
			raw:      generate2000FilesV2JSON("rev-v2-2000"),
		},
	}
}

func TestLoadManifestMatchesLegacy(t *testing.T) {
	for _, tc := range validManifestCorpora() {
		t.Run(tc.name, func(t *testing.T) {
			store := newV2TestStore(t)
			writeRawManifest(t, store, tc.revision, tc.raw)

			want, err := legacyLoadManifest(store, tc.revision)
			if err != nil {
				t.Fatalf("legacyLoadManifest 失败: %v", err)
			}

			var got [3]*Manifest
			for i := range got {
				m, err := store.LoadManifest(tc.revision)
				if err != nil {
					t.Fatalf("第 %d 次 LoadManifest 失败: %v", i+1, err)
				}
				if !reflect.DeepEqual(m, want) {
					t.Fatalf("第 %d 次 LoadManifest 返回值与 legacy 不一致", i+1)
				}
				got[i] = m
			}
			if got[0] == got[1] || got[0] == got[2] || got[1] == got[2] {
				t.Fatalf("三次 LoadManifest 返回的指针必须互不相同: %p %p %p", got[0], got[1], got[2])
			}
		})
	}
}

type manifestErrorCase struct {
	name           string
	expectNotExist bool
	prepare        func(t *testing.T, store *Store, revision string)
}

func manifestErrorCases() []manifestErrorCase {
	validSample := `{"schema_version":2,"revision":"rev-err","segments":[{"id":"seg-1","chunks_checksum":"sum-1"}],"files":{"a.go":{"content_hash":"h","chunk_count":1,"segment_id":"seg-1"}}}`
	truncated := validSample[:len(validSample)/2]
	writeContent := func(content string) func(t *testing.T, store *Store, revision string) {
		return func(t *testing.T, store *Store, revision string) {
			t.Helper()
			writeRawManifest(t, store, revision, []byte(content))
		}
	}
	return []manifestErrorCase{
		{
			name:           "file_not_exist",
			expectNotExist: true,
			prepare: func(t *testing.T, store *Store, revision string) {
				t.Helper()
				if err := os.Remove(manifestFilePath(store, revision)); err != nil && !os.IsNotExist(err) {
					t.Fatalf("删除 manifest 失败: %v", err)
				}
			},
		},
		{
			name: "path_is_directory",
			prepare: func(t *testing.T, store *Store, revision string) {
				t.Helper()
				path := manifestFilePath(store, revision)
				if err := os.RemoveAll(path); err != nil {
					t.Fatalf("清理路径失败: %v", err)
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatalf("创建目录失败: %v", err)
				}
			},
		},
		{
			name:    "empty_file",
			prepare: writeContent(``),
		},
		{
			name:    "not_json",
			prepare: writeContent(`not valid json at all`),
		},
		{
			name:    "truncated_json",
			prepare: writeContent(truncated),
		},
		{
			name:    "wrong_field_type",
			prepare: writeContent(`{"schema_version":2,"revision":"rev-err","files":5,"segments":[{"id":"seg-1","chunks_checksum":"sum-1"}]}`),
		},
		{
			name:    "bad_time_format",
			prepare: writeContent(`{"schema_version":2,"revision":"rev-err","created_at":"yesterday","segments":[{"id":"seg-1","chunks_checksum":"sum-1"}]}`),
		},
		{
			name:    "schema_version_3",
			prepare: writeContent(`{"schema_version":3,"revision":"rev-err","segments":[{"id":"seg-1","chunks_checksum":"sum-1"}]}`),
		},
		{
			name:    "v1_missing_segment_id",
			prepare: writeContent(`{"schema_version":1,"revision":"rev-err","chunks_checksum":"sum-1"}`),
		},
		{
			name:    "v2_empty_segments",
			prepare: writeContent(`{"schema_version":2,"revision":"rev-err","segments":[]}`),
		},
		{
			name:    "v2_segment_missing_chunks_checksum",
			prepare: writeContent(`{"schema_version":2,"revision":"rev-err","segments":[{"id":"seg-1","chunks_checksum":"sum-1"},{"id":"seg-2"}]}`),
		},
	}
}

func TestLoadManifestErrorsMatchLegacy(t *testing.T) {
	for _, tc := range manifestErrorCases() {
		t.Run(tc.name, func(t *testing.T) {
			store := newV2TestStore(t)
			const rev = "rev-err"
			tc.prepare(t, store, rev)

			legacyM, legacyErr := legacyLoadManifest(store, rev)
			if legacyM != nil || legacyErr == nil {
				t.Fatalf("legacyLoadManifest 应返回 nil 与错误，实际 manifest=%v err=%v", legacyM, legacyErr)
			}

			gotM, gotErr := store.LoadManifest(rev)
			if gotM != nil || gotErr == nil {
				t.Fatalf("LoadManifest 应返回 nil 与错误，实际 manifest=%v err=%v", gotM, gotErr)
			}
			if gotErr.Error() != legacyErr.Error() {
				t.Fatalf("错误文本不一致: got=%q want=%q", gotErr.Error(), legacyErr.Error())
			}
			if tc.expectNotExist {
				if !os.IsNotExist(legacyErr) || !os.IsNotExist(gotErr) {
					t.Fatalf("两边都应满足 os.IsNotExist: legacy=%v got=%v", legacyErr, gotErr)
				}
			}
		})
	}
}

func mutateManifestContainers(m *Manifest) {
	if m.Files == nil {
		m.Files = map[string]FileEntry{"__added__.go": {ContentHash: "added", ChunkCount: 9}}
	} else {
		var keys []string
		for k := range m.Files {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if len(keys) >= 1 {
			entry := m.Files[keys[0]]
			entry.ContentHash = "mutated-hash"
			m.Files[keys[0]] = entry
		}
		if len(keys) >= 2 {
			delete(m.Files, keys[1])
		} else if len(keys) == 1 {
			delete(m.Files, keys[0])
		}
		m.Files["__added__.go"] = FileEntry{ContentHash: "added", ChunkCount: 9}
	}

	if len(m.Segments) > 0 {
		m.Segments[0].ID = "mutated-seg"
	}
	m.Segments = append(m.Segments, SegmentRef{ID: "appended-seg", ChunksChecksum: "appended-sum"})

	if len(m.Tombstones) > 0 {
		m.Tombstones[0] = "mutated-tombstone.go"
	}
	m.Tombstones = append(m.Tombstones, "appended-tombstone.go")

	if m.ChunkerCapabilities == nil {
		m.ChunkerCapabilities = map[string]string{"__added_lang__": "mutated"}
	} else {
		var keys []string
		for k := range m.ChunkerCapabilities {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if len(keys) > 0 {
			delete(m.ChunkerCapabilities, keys[0])
		}
		m.ChunkerCapabilities["__added_lang__"] = "mutated"
	}
}

func TestManifestCloneIsDeepAndEqual(t *testing.T) {
	for _, tc := range validManifestCorpora() {
		t.Run(tc.name, func(t *testing.T) {
			store := newV2TestStore(t)
			writeRawManifest(t, store, tc.revision, tc.raw)

			m, err := legacyLoadManifest(store, tc.revision)
			if err != nil {
				t.Fatalf("legacyLoadManifest 失败: %v", err)
			}
			baseline, err := legacyLoadManifest(store, tc.revision)
			if err != nil {
				t.Fatalf("保存对照组失败: %v", err)
			}

			cloned := m.Clone()
			if cloned == m {
				t.Fatalf("Clone 返回的指针不得与原对象相同: %p", cloned)
			}
			if !reflect.DeepEqual(cloned, m) {
				t.Fatalf("Clone 结果与原对象不一致")
			}

			mutateManifestContainers(cloned)

			if !reflect.DeepEqual(m, baseline) {
				t.Fatalf("修改 Clone 的容器后原对象被影响")
			}
		})
	}
}

func isReferenceKind(k reflect.Kind) bool {
	switch k {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return true
	default:
		return false
	}
}

func TestManifestCloneCoversReferenceFields(t *testing.T) {
	timeType := reflect.TypeOf(time.Time{})
	allowedTopLevelRef := map[string]bool{
		"ChunkerCapabilities": true,
		"Files":               true,
		"Segments":            true,
		"Tombstones":          true,
	}
	allowedTopLevelTime := map[string]bool{
		"CreatedAt":   true,
		"ActivatedAt": true,
	}

	var checkNoReference func(typ reflect.Type, path string)
	checkNoReference = func(typ reflect.Type, path string) {
		if typ == timeType {
			t.Errorf("%s (%s): 新增了 time.Time 字段，必须确认 manifestCacheable 覆盖它并同步本名单", path, typ)
			return
		}
		if isReferenceKind(typ.Kind()) {
			t.Errorf("%s (%s): 新增了引用类型字段，必须同步修改 Manifest.Clone 与本名单", path, typ)
			return
		}
		switch typ.Kind() {
		case reflect.Struct:
			for i := range typ.NumField() {
				f := typ.Field(i)
				checkNoReference(f.Type, path+"."+f.Name)
			}
		case reflect.Array:
			checkNoReference(typ.Elem(), path+"[]")
		}
	}

	manifestType := reflect.TypeOf(Manifest{})
	var foundTopLevelRef []string
	var foundTopLevelTime []string
	for i := range manifestType.NumField() {
		f := manifestType.Field(i)
		fieldPath := "Manifest." + f.Name
		if f.Type == timeType {
			foundTopLevelTime = append(foundTopLevelTime, f.Name)
			if !allowedTopLevelTime[f.Name] {
				t.Errorf("%s (%s): 新增了 time.Time 字段，必须确认 manifestCacheable 覆盖它并同步本名单", fieldPath, f.Type)
			}
			continue
		}
		if isReferenceKind(f.Type.Kind()) {
			foundTopLevelRef = append(foundTopLevelRef, f.Name)
			if !allowedTopLevelRef[f.Name] {
				t.Errorf("%s (%s): 新增了引用类型字段，必须同步修改 Manifest.Clone 与本名单", fieldPath, f.Type)
				continue
			}
			switch f.Type.Kind() {
			case reflect.Map:
				checkNoReference(f.Type.Key(), fieldPath+"[key]")
				checkNoReference(f.Type.Elem(), fieldPath+"[val]")
			case reflect.Slice:
				checkNoReference(f.Type.Elem(), fieldPath+"[]")
			default:
				t.Errorf("%s (%s): 顶层引用字段不是 map 或 slice，必须同步修改 Manifest.Clone 与本名单", fieldPath, f.Type)
			}
			continue
		}
		checkNoReference(f.Type, fieldPath)
	}

	slices.Sort(foundTopLevelRef)
	wantTopLevelRef := []string{"ChunkerCapabilities", "Files", "Segments", "Tombstones"}
	if !slices.Equal(foundTopLevelRef, wantTopLevelRef) {
		t.Fatalf("顶层引用字段名单不匹配: got=%v want=%v（新增了引用类型字段，必须同步修改 Manifest.Clone 与本名单）", foundTopLevelRef, wantTopLevelRef)
	}
	slices.Sort(foundTopLevelTime)
	wantTopLevelTime := []string{"ActivatedAt", "CreatedAt"}
	if !slices.Equal(foundTopLevelTime, wantTopLevelTime) {
		t.Fatalf("顶层 time.Time 字段名单不匹配: got=%v want=%v（新增了 time.Time 字段，必须确认 manifestCacheable 覆盖它并同步本名单）", foundTopLevelTime, wantTopLevelTime)
	}
}

func newCacheTestStore(t *testing.T, budget int64) *Store {
	t.Helper()
	store := newV2TestStore(t)
	store.manifests = &manifestCache{budget: budget}
	return store
}

func newCountingUnmarshal() (func([]byte, any) error, *atomic.Int64) {
	var count atomic.Int64
	fn := func(data []byte, v any) error {
		count.Add(1)
		return json.Unmarshal(data, v)
	}
	return fn, &count
}

func cacheKeysAndCheckInvariant(t *testing.T, cache *manifestCache) []string {
	t.Helper()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	var sum int64
	keys := make([]string, 0, len(cache.entries))
	for k, entry := range cache.entries {
		if entry == nil {
			t.Fatalf("记录表键 %q 的条目为 nil", k)
		}
		sum += int64(len(entry.raw))
		keys = append(keys, k)
	}
	if sum != cache.bytes {
		t.Fatalf("记录表 bytes 不变式被破坏: 记录值=%d 实际之和=%d", cache.bytes, sum)
	}
	if cache.bytes > cache.budget {
		t.Fatalf("记录表 bytes 超出预算: bytes=%d budget=%d", cache.bytes, cache.budget)
	}
	slices.Sort(keys)
	return keys
}

func cacheHasKey(t *testing.T, cache *manifestCache, path string) bool {
	t.Helper()
	return slices.Contains(cacheKeysAndCheckInvariant(t, cache), path)
}

func cacheEntryManifestPtr(cache *manifestCache, path string) *Manifest {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if entry := cache.entries[path]; entry != nil {
		return entry.manifest
	}
	return nil
}

func sampleV2ManifestJSON(revision string, contentHash string) []byte {
	return []byte(fmt.Sprintf(`{
  "schema_version": 2,
  "engine_id": "local-hybrid",
  "engine_version": "stage4",
  "revision": %q,
  "chunker_id": "default",
  "chunker_version": "8",
  "chunker_capabilities": {"go": "ast", "md": "fallback"},
  "lexical_engine": "bleve",
  "lexical_version": "v2.5.7",
  "files": {
    "a.go": {"content_hash": %q, "chunk_count": 2, "segment_id": "seg-1"},
    "b.go": {"content_hash": "bbbbbbbbbbbbbbbb", "chunk_count": 1, "segment_id": "seg-1"}
  },
  "counts": {"files": 2, "chunks": 3, "bytes": 100},
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1", "counts": {"files": 2, "chunks": 3, "bytes": 100}}],
  "tombstones": ["gone.go"],
  "created_at": "2026-12-11T01:02:03Z",
  "activated_at": "2026-12-11T01:02:04Z"
}`, revision, contentHash))
}

func TestManifestCacheReusesUnchangedFile(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-reuse"
	path := writeRawManifest(t, store, rev, sampleV2ManifestJSON(rev, "1111111111111111"))

	want, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}

	unmarshal, count := newCountingUnmarshal()
	var got [3]*Manifest
	for i := range got {
		m, err := store.loadManifest(rev, unmarshal)
		if err != nil {
			t.Fatalf("第 %d 次 loadManifest 失败: %v", i+1, err)
		}
		if !reflect.DeepEqual(m, want) {
			t.Fatalf("第 %d 次 loadManifest 结果与 legacy 不一致", i+1)
		}
		got[i] = m
	}

	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("记录表应包含 %s", path)
	}
	cachedPtr := cacheEntryManifestPtr(store.manifests, path)
	if got[0] == got[1] || got[0] == got[2] || got[1] == got[2] {
		t.Fatalf("三次返回指针必须互不相同: %p %p %p", got[0], got[1], got[2])
	}
	for i, m := range got {
		if m == cachedPtr {
			t.Fatalf("第 %d 次返回指针不得等于记录表内指针 %p", i+1, cachedPtr)
		}
	}
	if decodes := count.Load(); decodes != 1 {
		t.Fatalf("未变化的文件连续读三次应只解码 1 次，实际 %d 次", decodes)
	}
}

func TestManifestCacheDetectsReplacedFile(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-replace"
	path := writeRawManifest(t, store, rev, sampleV2ManifestJSON(rev, "1111111111111111"))

	unmarshal, count := newCountingUnmarshal()
	if _, err := store.loadManifest(rev, unmarshal); err != nil {
		t.Fatalf("首次 loadManifest 失败: %v", err)
	}
	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("首次读取后记录表应包含 %s", path)
	}

	if err := writeFileAtomic(path, sampleV2ManifestJSON(rev, "2222222222222222")); err != nil {
		t.Fatalf("原子替换 manifest 失败: %v", err)
	}
	wantNew, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}

	gotNew, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("替换后 loadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotNew, wantNew) {
		t.Fatalf("替换后返回值与 legacy 不一致")
	}
	if decodes := count.Load(); decodes != 2 {
		t.Fatalf("替换后解码次数应为 2，实际 %d", decodes)
	}

	gotAgain, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("再次 loadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotAgain, wantNew) {
		t.Fatalf("再次读取返回值与 legacy 不一致")
	}
	if decodes := count.Load(); decodes != 2 {
		t.Fatalf("替换后再读一次应命中，解码次数应仍为 2，实际 %d", decodes)
	}
	cacheKeysAndCheckInvariant(t, store.manifests)
}

func TestManifestCacheDetectsSameSizeRewriteWithSameMtime(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-inplace"
	const oldHash = "1111111111111111"
	const newHash = "9999999999999999"
	origRaw := sampleV2ManifestJSON(rev, oldHash)
	path := writeRawManifest(t, store, rev, origRaw)

	wantOrig, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}

	unmarshal, count := newCountingUnmarshal()
	if _, err := store.loadManifest(rev, unmarshal); err != nil {
		t.Fatalf("首次 loadManifest 失败: %v", err)
	}
	gotWarm, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("改写前再次 loadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotWarm, wantOrig) {
		t.Fatalf("改写前命中返回值与原始内容不一致")
	}
	if decodes := count.Load(); decodes != 1 {
		t.Fatalf("改写前再次读取应命中记录，解码次数应仍为 1，实际 %d", decodes)
	}
	infoBefore, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat 失败: %v", err)
	}

	offset := bytes.Index(origRaw, []byte(oldHash))
	if offset < 0 {
		t.Fatalf("未在原始字节中找到 %s", oldHash)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile 失败: %v", err)
	}
	if _, err := f.WriteAt([]byte(newHash), int64(offset)); err != nil {
		f.Close()
		t.Fatalf("WriteAt 失败: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
	if err := os.Chtimes(path, infoBefore.ModTime(), infoBefore.ModTime()); err != nil {
		t.Fatalf("Chtimes 失败: %v", err)
	}

	infoAfter, err := os.Stat(path)
	if err != nil {
		t.Fatalf("改写后 stat 失败: %v", err)
	}
	if !os.SameFile(infoBefore, infoAfter) {
		t.Skip("当前文件系统原地改写后 os.SameFile 不成立，无法构造该场景")
	}
	if infoBefore.Size() != infoAfter.Size() {
		t.Skipf("当前文件系统改写后文件大小变化 (%d -> %d)，无法构造该场景", infoBefore.Size(), infoAfter.Size())
	}
	if !infoBefore.ModTime().Equal(infoAfter.ModTime()) {
		t.Skipf("当前文件系统 Chtimes 后 ModTime 不相等 (%v -> %v)，无法构造该场景", infoBefore.ModTime(), infoAfter.ModTime())
	}

	wantNew, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("改写后 legacyLoadManifest 失败: %v", err)
	}
	gotNew, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("原地等长改写后 loadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotNew, wantNew) {
		t.Fatalf("原地等长改写后返回值与 legacy 不一致")
	}
	if decodes := count.Load(); decodes != 2 {
		t.Fatalf("原地等长改写后解码次数应为 2，实际 %d", decodes)
	}

	f, err = os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("写回原内容 OpenFile 失败: %v", err)
	}
	if _, err := f.WriteAt([]byte(oldHash), int64(offset)); err != nil {
		f.Close()
		t.Fatalf("写回原内容 WriteAt 失败: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("写回原内容 Close 失败: %v", err)
	}
	if err := os.Chtimes(path, infoBefore.ModTime(), infoBefore.ModTime()); err != nil {
		t.Fatalf("写回原内容 Chtimes 失败: %v", err)
	}

	gotRestored, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("写回原内容后 loadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotRestored, wantOrig) {
		t.Fatalf("写回原内容后返回值与原始内容不一致")
	}
	if decodes := count.Load(); decodes != 3 {
		t.Fatalf("写回原内容后解码次数应为 3，实际 %d", decodes)
	}
	cacheKeysAndCheckInvariant(t, store.manifests)
}

func TestManifestCacheErrorsWithWarmRecord(t *testing.T) {
	for _, tc := range manifestErrorCases() {
		t.Run(tc.name, func(t *testing.T) {
			store := newCacheTestStore(t, manifestCacheBudget)
			const rev = "rev-err"
			validRaw := sampleV2ManifestJSON(rev, "1111111111111111")
			path := writeRawManifest(t, store, rev, validRaw)

			if _, err := store.LoadManifest(rev); err != nil {
				t.Fatalf("预热 LoadManifest 失败: %v", err)
			}
			if !cacheHasKey(t, store.manifests, path) {
				t.Fatalf("预热后记录表应包含 %s", path)
			}

			tc.prepare(t, store, rev)

			legacyM, legacyErr := legacyLoadManifest(store, rev)
			if legacyM != nil || legacyErr == nil {
				t.Fatalf("legacyLoadManifest 应返回 nil 与错误，实际 manifest=%v err=%v", legacyM, legacyErr)
			}

			gotM, gotErr := store.LoadManifest(rev)
			if gotM != nil || gotErr == nil {
				t.Fatalf("LoadManifest 应返回 nil 与错误，实际 manifest=%v err=%v", gotM, gotErr)
			}
			if gotErr.Error() != legacyErr.Error() {
				t.Fatalf("错误文本不一致: got=%q want=%q", gotErr.Error(), legacyErr.Error())
			}
			if tc.expectNotExist {
				if !os.IsNotExist(legacyErr) || !os.IsNotExist(gotErr) {
					t.Fatalf("两边都应满足 os.IsNotExist: legacy=%v got=%v", legacyErr, gotErr)
				}
			}
			if cacheHasKey(t, store.manifests, path) {
				t.Fatalf("失败后记录表不应再保留 %s", path)
			}

			if err := os.RemoveAll(path); err != nil {
				t.Fatalf("恢复前清理路径失败: %v", err)
			}
			writeRawManifest(t, store, rev, validRaw)
			wantRecovered, err := legacyLoadManifest(store, rev)
			if err != nil {
				t.Fatalf("恢复后 legacyLoadManifest 失败: %v", err)
			}
			gotRecovered, err := store.LoadManifest(rev)
			if err != nil {
				t.Fatalf("写回合法内容后 LoadManifest 失败: %v", err)
			}
			if !reflect.DeepEqual(gotRecovered, wantRecovered) {
				t.Fatalf("恢复后返回值与 legacy 不一致")
			}
			if !cacheHasKey(t, store.manifests, path) {
				t.Fatalf("恢复后记录表应重新包含 %s", path)
			}
		})
	}
}

func TestManifestCacheCallerMutationDoesNotLeak(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-mutate"
	writeRawManifest(t, store, rev, sampleV2ManifestJSON(rev, "1111111111111111"))

	want, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}

	unmarshal, count := newCountingUnmarshal()
	first, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("首次 loadManifest 失败: %v", err)
	}
	mutateManifestContainers(first)

	second, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("第 2 次 loadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(second, want) {
		t.Fatalf("第 2 次返回值受到首次调用方修改影响")
	}
	// 再修改一次命中返回的对象，验证后续命中不受影响。
	mutateManifestContainers(second)

	third, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("第 3 次 loadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(third, want) {
		t.Fatalf("第 3 次返回值受到命中调用方修改影响")
	}
	if decodes := count.Load(); decodes != 1 {
		t.Fatalf("连续三次读取应只解码 1 次，实际 %d 次", decodes)
	}
	cacheKeysAndCheckInvariant(t, store.manifests)
}

func TestManifestCacheSkipsNonUTCTimes(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-non-utc"
	offsetRaw := []byte(`{
  "schema_version": 2,
  "revision": "rev-non-utc",
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1"}],
  "created_at": "2026-12-11T08:00:00Z",
  "activated_at": "2026-12-11T13:30:00+05:30"
}`)
	utcRaw := []byte(`{
  "schema_version": 2,
  "revision": "rev-non-utc",
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1"}],
  "created_at": "2026-12-11T08:00:00Z",
  "activated_at": "2026-12-11T08:00:01Z"
}`)
	path := writeRawManifest(t, store, rev, offsetRaw)

	wantOffset, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}
	unmarshal, count := newCountingUnmarshal()
	for i := range 3 {
		got, err := store.loadManifest(rev, unmarshal)
		if err != nil {
			t.Fatalf("第 %d 次读取带偏移 manifest 失败: %v", i+1, err)
		}
		if !reflect.DeepEqual(got, wantOffset) {
			t.Fatalf("第 %d 次读取带偏移 manifest 与 legacy 不一致", i+1)
		}
	}
	if decodes := count.Load(); decodes != 3 {
		t.Fatalf("带偏移时间的 manifest 连续读三次应解码 3 次，实际 %d 次", decodes)
	}
	if keys := cacheKeysAndCheckInvariant(t, store.manifests); len(keys) != 0 {
		t.Fatalf("带偏移时间的 manifest 不应进入记录表，实际键=%v", keys)
	}

	if err := writeFileAtomic(path, utcRaw); err != nil {
		t.Fatalf("写入 UTC manifest 失败: %v", err)
	}
	if _, err := store.loadManifest(rev, unmarshal); err != nil {
		t.Fatalf("读取 UTC manifest 失败: %v", err)
	}
	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("UTC manifest 应进入记录表")
	}

	if err := writeFileAtomic(path, offsetRaw); err != nil {
		t.Fatalf("换回带偏移 manifest 失败: %v", err)
	}
	gotBack, err := store.loadManifest(rev, unmarshal)
	if err != nil {
		t.Fatalf("换回带偏移 manifest 读取失败: %v", err)
	}
	if !reflect.DeepEqual(gotBack, wantOffset) {
		t.Fatalf("换回带偏移 manifest 返回值与 legacy 不一致")
	}
	if cacheHasKey(t, store.manifests, path) {
		t.Fatalf("换回带偏移 manifest 后记录表不应再保留 %s", path)
	}
}

func TestManifestCacheTimeLocalChangeIsRespected(t *testing.T) {
	origLocal := time.Local
	t.Cleanup(func() { time.Local = origLocal })

	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-local-tz"
	writeRawManifest(t, store, rev, []byte(`{
  "schema_version": 2,
  "revision": "rev-local-tz",
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1"}],
  "created_at": "2026-12-11T13:30:00+05:30",
  "activated_at": "2026-12-11T08:00:00Z"
}`))

	time.Local = time.FixedZone("ZONE-A", 19800)
	wantA, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("ZONE-A legacyLoadManifest 失败: %v", err)
	}
	gotA, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("ZONE-A LoadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotA, wantA) {
		t.Fatalf("ZONE-A 下返回值与 legacy 不一致")
	}

	time.Local = time.FixedZone("ZONE-B", 19800)
	wantB, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("ZONE-B legacyLoadManifest 失败: %v", err)
	}
	gotB, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("ZONE-B LoadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotB, wantB) {
		t.Fatalf("ZONE-B 下返回值与 legacy 不一致")
	}
	if gotLoc := gotB.CreatedAt.Location().String(); gotLoc != "ZONE-B" {
		t.Fatalf("ZONE-B 下 CreatedAt.Location 应为 ZONE-B，实际 %q", gotLoc)
	}
	if keys := cacheKeysAndCheckInvariant(t, store.manifests); len(keys) != 0 {
		t.Fatalf("带偏移时间的 manifest 不应进入记录表，实际键=%v", keys)
	}
}

func TestManifestCacheSkipsWhenLocalIsUTC(t *testing.T) {
	origLocal := time.Local
	t.Cleanup(func() { time.Local = origLocal })

	store := newCacheTestStore(t, manifestCacheBudget)
	const revPlusZero = "rev-plus-zero"
	const revBothZ = "rev-both-z"
	writeRawManifest(t, store, revPlusZero, []byte(`{
  "schema_version": 2,
  "revision": "rev-plus-zero",
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1"}],
  "created_at": "2026-12-11T08:00:00+00:00",
  "activated_at": "2026-12-11T08:00:01Z"
}`))
	writeRawManifest(t, store, revBothZ, []byte(`{
  "schema_version": 2,
  "revision": "rev-both-z",
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1"}],
  "created_at": "2026-12-11T08:00:00Z",
  "activated_at": "2026-12-11T08:00:01Z"
}`))

	time.Local = time.UTC
	unmarshal1, count1 := newCountingUnmarshal()
	for i := range 2 {
		want, err := legacyLoadManifest(store, revPlusZero)
		if err != nil {
			t.Fatalf("legacyLoadManifest(%s) 失败: %v", revPlusZero, err)
		}
		got, err := store.loadManifest(revPlusZero, unmarshal1)
		if err != nil {
			t.Fatalf("第 %d 次读取 %s 失败: %v", i+1, revPlusZero, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("第 %d 次读取 %s 与 legacy 不一致", i+1, revPlusZero)
		}
	}
	if decodes := count1.Load(); decodes != 2 {
		t.Fatalf("time.Local=UTC 下 +00:00 manifest 读两次应解码 2 次，实际 %d 次", decodes)
	}
	if keys := cacheKeysAndCheckInvariant(t, store.manifests); len(keys) != 0 {
		t.Fatalf("time.Local=UTC 下记录表应为空，实际 %v", keys)
	}

	unmarshal2, count2 := newCountingUnmarshal()
	for i := range 2 {
		want, err := legacyLoadManifest(store, revBothZ)
		if err != nil {
			t.Fatalf("legacyLoadManifest(%s) 失败: %v", revBothZ, err)
		}
		got, err := store.loadManifest(revBothZ, unmarshal2)
		if err != nil {
			t.Fatalf("第 %d 次读取 %s 失败: %v", i+1, revBothZ, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("第 %d 次读取 %s 与 legacy 不一致", i+1, revBothZ)
		}
	}
	if decodes := count2.Load(); decodes != 2 {
		t.Fatalf("time.Local=UTC 下 Z 结尾 manifest 读两次也应解码 2 次，实际 %d 次", decodes)
	}
	if keys := cacheKeysAndCheckInvariant(t, store.manifests); len(keys) != 0 {
		t.Fatalf("time.Local=UTC 下 Z 结尾 manifest 也不应入表，实际 %v", keys)
	}

	time.Local = time.FixedZone("X", 0)
	wantX, err := legacyLoadManifest(store, revPlusZero)
	if err != nil {
		t.Fatalf("FixedZone(X, 0) 下 legacyLoadManifest 失败: %v", err)
	}
	gotX, err := store.LoadManifest(revPlusZero)
	if err != nil {
		t.Fatalf("FixedZone(X, 0) 下 LoadManifest 失败: %v", err)
	}
	if !reflect.DeepEqual(gotX, wantX) {
		t.Fatalf("FixedZone(X, 0) 下返回值与 legacy 不一致")
	}
	if loc := gotX.CreatedAt.Location().String(); loc != "X" {
		t.Fatalf("FixedZone(X, 0) 下 CreatedAt.Location 应为 X，实际 %q", loc)
	}
	cacheKeysAndCheckInvariant(t, store.manifests)

	time.Local = nil
	unmarshalNil, countNil := newCountingUnmarshal()
	for i := range 2 {
		want, err := legacyLoadManifest(store, revPlusZero)
		if err != nil {
			t.Fatalf("time.Local=nil 下 legacyLoadManifest(%s) 失败: %v", revPlusZero, err)
		}
		got, err := store.loadManifest(revPlusZero, unmarshalNil)
		if err != nil {
			t.Fatalf("time.Local=nil 下第 %d 次读取 %s 失败: %v", i+1, revPlusZero, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("time.Local=nil 下第 %d 次读取 %s 与 legacy 不一致", i+1, revPlusZero)
		}
	}
	if decodes := countNil.Load(); decodes != 2 {
		t.Fatalf("time.Local=nil 下 +00:00 manifest 读两次应解码 2 次，实际 %d 次", decodes)
	}
	if cacheHasKey(t, store.manifests, manifestFilePath(store, revPlusZero)) {
		t.Fatalf("time.Local=nil 下 +00:00 manifest 不应在记录表里")
	}

	// 此前在非 UTC/nil 本地时区写入的 Z 结尾记录，切到 time.Local=time.UTC 后仍可命中。
	time.Local = origLocal
	unmarshalHit, countHit := newCountingUnmarshal()
	if _, err := store.loadManifest(revBothZ, unmarshalHit); err != nil {
		t.Fatalf("原 time.Local 下读取 %s 失败: %v", revBothZ, err)
	}
	if decodes := countHit.Load(); decodes != 1 {
		t.Fatalf("原 time.Local 下首次读取应解码 1 次，实际 %d 次", decodes)
	}
	if !cacheHasKey(t, store.manifests, manifestFilePath(store, revBothZ)) {
		t.Fatalf("原 time.Local 下 Z 结尾 manifest 应进入记录表")
	}

	time.Local = time.UTC
	wantUTC, err := legacyLoadManifest(store, revBothZ)
	if err != nil {
		t.Fatalf("切到 time.UTC 后 legacyLoadManifest(%s) 失败: %v", revBothZ, err)
	}
	gotUTC, err := store.loadManifest(revBothZ, unmarshalHit)
	if err != nil {
		t.Fatalf("切到 time.UTC 后读取 %s 失败: %v", revBothZ, err)
	}
	if decodes := countHit.Load(); decodes != 1 {
		t.Fatalf("切到 time.UTC 后命中此前写入的 Z 结尾记录不应重新解码，实际 %d 次", decodes)
	}
	if !reflect.DeepEqual(gotUTC, wantUTC) {
		t.Fatalf("切到 time.UTC 后命中返回值与 legacy 不一致")
	}
	cacheKeysAndCheckInvariant(t, store.manifests)
}

func TestManifestCacheBudgetEvictsLeastRecentlyUsed(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	revs := []string{"rev-1", "rev-2", "rev-3", "rev-4", "rev-5"}
	hashes := []string{
		"1111111111111111",
		"2222222222222222",
		"3333333333333333",
		"4444444444444444",
		"5555555555555555",
	}
	paths := make([]string, len(revs))
	var fileSize int64
	for i, rev := range revs {
		raw := sampleV2ManifestJSON(rev, hashes[i])
		paths[i] = writeRawManifest(t, store, rev, raw)
		if i == 0 {
			fileSize = int64(len(raw))
		} else if int64(len(raw)) != fileSize {
			t.Fatalf("第 %d 份文件长度不一致: got=%d want=%d", i+1, len(raw), fileSize)
		}
	}
	store.manifests = &manifestCache{budget: 3*fileSize + 1}

	assertKeys := func(step string, want ...string) {
		t.Helper()
		slices.Sort(want)
		got := cacheKeysAndCheckInvariant(t, store.manifests)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: 表内键不符: got=%v want=%v", step, got, want)
		}
	}

	for i := range 3 {
		if _, err := store.LoadManifest(revs[i]); err != nil {
			t.Fatalf("读取 %s 失败: %v", revs[i], err)
		}
		assertKeys("读取 "+revs[i], paths[:i+1]...)
	}

	// 再读一次 rev-1 刷新先后。
	if _, err := store.LoadManifest(revs[0]); err != nil {
		t.Fatalf("再次读取 rev-1 失败: %v", err)
	}
	assertKeys("再次读取 rev-1", paths[0], paths[1], paths[2])

	// 读 rev-4，应淘汰最久未使用的 rev-2。
	if _, err := store.LoadManifest(revs[3]); err != nil {
		t.Fatalf("读取 rev-4 失败: %v", err)
	}
	assertKeys("读取 rev-4", paths[0], paths[2], paths[3])

	// 用不相同的字节直接调用 lookup，不得命中也不得刷新 rev-3 的先后。
	if m := store.manifests.lookup(paths[2], []byte("different-bytes")); m != nil {
		t.Fatalf("字节不同时 lookup 应返回 nil，实际 %v", m)
	}
	assertKeys("对 rev-3 字节不匹配 lookup 后", paths[0], paths[2], paths[3])

	// 读 rev-5，rev-3 未被刷新因此应被淘汰。
	if _, err := store.LoadManifest(revs[4]); err != nil {
		t.Fatalf("读取 rev-5 失败: %v", err)
	}
	assertKeys("读取 rev-5", paths[0], paths[3], paths[4])
}

func TestManifestCacheSkipsOversizedManifest(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-oversized"
	shortRaw := sampleV2ManifestJSON(rev, "1111111111111111")
	path := writeRawManifest(t, store, rev, shortRaw)

	store.manifests = &manifestCache{budget: int64(len(shortRaw)) - 1}
	unmarshal, count := newCountingUnmarshal()
	for i := range 2 {
		if _, err := store.loadManifest(rev, unmarshal); err != nil {
			t.Fatalf("超预算第 %d 次读取失败: %v", i+1, err)
		}
	}
	if decodes := count.Load(); decodes != 2 {
		t.Fatalf("超预算文件读两次应解码 2 次，实际 %d 次", decodes)
	}
	if keys := cacheKeysAndCheckInvariant(t, store.manifests); len(keys) != 0 {
		t.Fatalf("超预算文件不应留在表里，实际 %v", keys)
	}

	// 同键旧记录在文件变大超过预算后应被删除。
	store.manifests = &manifestCache{budget: int64(len(shortRaw))}
	wantShort, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest(短内容) 失败: %v", err)
	}
	if _, err := store.LoadManifest(rev); err != nil {
		t.Fatalf("正好容下预算时读取失败: %v", err)
	}
	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("短内容应进入记录表")
	}

	longerRaw := []byte(fmt.Sprintf(`{
  "schema_version": 2,
  "engine_id": "local-hybrid",
  "engine_version": "stage4",
  "revision": %q,
  "chunker_id": "default",
  "chunker_version": "8",
  "chunker_capabilities": {"go": "ast", "md": "fallback"},
  "lexical_engine": "bleve",
  "lexical_version": "v2.5.7",
  "files": {
    "a.go": {"content_hash": "9999999999999999", "chunk_count": 2, "segment_id": "seg-1"},
    "b.go": {"content_hash": "bbbbbbbbbbbbbbbb", "chunk_count": 1, "segment_id": "seg-1"},
    "c.go": {"content_hash": "cccccccccccccccc", "chunk_count": 4, "segment_id": "seg-1"}
  },
  "counts": {"files": 3, "chunks": 7, "bytes": 220},
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1", "counts": {"files": 3, "chunks": 7, "bytes": 220}}],
  "tombstones": ["gone.go"],
  "created_at": "2026-12-11T01:02:03Z",
  "activated_at": "2026-12-11T01:02:04Z"
}`, rev))
	if len(longerRaw) <= len(shortRaw) {
		t.Fatalf("更长内容长度(%d)必须大于短内容(%d)", len(longerRaw), len(shortRaw))
	}
	if err := writeFileAtomic(path, longerRaw); err != nil {
		t.Fatalf("写入更长内容失败: %v", err)
	}
	wantLonger, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}
	if reflect.DeepEqual(wantLonger, wantShort) {
		t.Fatalf("更长内容解码结果必须与短内容不同")
	}
	gotLonger, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("读取更长超预算内容失败: %v", err)
	}
	if !reflect.DeepEqual(gotLonger, wantLonger) {
		t.Fatalf("更长内容返回值与 legacy 不一致")
	}
	if keys := cacheKeysAndCheckInvariant(t, store.manifests); len(keys) != 0 {
		t.Fatalf("同键替换为超预算内容后应删除旧记录，实际 %v", keys)
	}
}

// TestManifestCacheRememberRejectsOversizedRaw 直接调用 remember：loadManifest 在拷贝解码结果之前
// 已经按预算判断过一次，remember 自身的判断保证不经 loadManifest 的调用也不会让合计字节数
// 超过预算，并且同键的旧记录不会留在表里。
func TestManifestCacheRememberRejectsOversizedRaw(t *testing.T) {
	cache := &manifestCache{budget: 8}
	cache.remember("same-key", []byte("12345678"), &Manifest{Revision: "fits"})
	if keys := cacheKeysAndCheckInvariant(t, cache); !slices.Equal(keys, []string{"same-key"}) {
		t.Fatalf("正好等于预算的内容应进入记录表，实际 %v", keys)
	}
	cache.remember("same-key", []byte("123456789"), &Manifest{Revision: "oversized"})
	if keys := cacheKeysAndCheckInvariant(t, cache); len(keys) != 0 {
		t.Fatalf("超过预算的内容不应保留，同键旧记录也应删除，实际 %v", keys)
	}
	cache.remember("other-key", []byte("1234"), &Manifest{Revision: "other"})
	cache.remember("big-key", []byte("123456789"), &Manifest{Revision: "oversized"})
	if keys := cacheKeysAndCheckInvariant(t, cache); !slices.Equal(keys, []string{"other-key"}) {
		t.Fatalf("超过预算的内容不应挤掉别的记录，实际 %v", keys)
	}
}

func TestManifestCacheRememberShrinksOversizedBuffer(t *testing.T) {
	cache := &manifestCache{budget: manifestCacheBudget}

	oversized := make([]byte, 100, 100+4096)
	for i := range oversized {
		oversized[i] = byte('a' + i%26)
	}
	expected := bytes.Clone(oversized)

	cache.remember("shrunk", oversized, &Manifest{Revision: "shrunk"})
	cacheKeysAndCheckInvariant(t, cache)

	cache.mu.Lock()
	shrunkEntry := cache.entries["shrunk"]
	cache.mu.Unlock()
	if shrunkEntry == nil {
		t.Fatalf("shrunk 应进入记录表")
	}
	if !bytes.Equal(shrunkEntry.raw, expected) {
		t.Fatalf("shrunk 记录内容与传入不一致")
	}
	if slack := cap(shrunkEntry.raw) - len(shrunkEntry.raw); slack > manifestRawSlack {
		t.Fatalf("shrunk 记录额外容量超过上限: slack=%d max=%d", slack, manifestRawSlack)
	}
	oversized[0] ^= 0xff
	if !bytes.Equal(cacheEntryRawCopy(cache, "shrunk"), expected) {
		t.Fatalf("修改传入的超大缓冲区切片不应影响记录表内字节")
	}

	tight := make([]byte, 100, 101)
	for i := range tight {
		tight[i] = byte('A' + i%26)
	}
	cache.remember("tight", tight, &Manifest{Revision: "tight"})
	cacheKeysAndCheckInvariant(t, cache)

	cache.mu.Lock()
	tightEntry := cache.entries["tight"]
	cache.mu.Unlock()
	if tightEntry == nil {
		t.Fatalf("tight 应进入记录表")
	}
	if !bytes.Equal(tightEntry.raw, tight) {
		t.Fatalf("tight 记录内容与传入不一致")
	}
	if &tightEntry.raw[0] != &tight[0] {
		t.Fatalf("容量只比长度多 1 的切片不应发生多余复制")
	}
}

func TestManifestCacheSameKeyGrowsWithinBudget(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-grow"
	shortRaw := sampleV2ManifestJSON(rev, "1111111111111111")
	path := writeRawManifest(t, store, rev, shortRaw)

	if _, err := store.LoadManifest(rev); err != nil {
		t.Fatalf("首次读取短内容失败: %v", err)
	}
	keys := cacheKeysAndCheckInvariant(t, store.manifests)
	if !slices.Equal(keys, []string{path}) {
		t.Fatalf("首次读取后记录表键不符: %v", keys)
	}

	longerRaw := []byte(fmt.Sprintf(`{
  "schema_version": 2,
  "engine_id": "local-hybrid",
  "engine_version": "stage4",
  "revision": %q,
  "chunker_id": "default",
  "chunker_version": "8",
  "chunker_capabilities": {"go": "ast", "md": "fallback"},
  "lexical_engine": "bleve",
  "lexical_version": "v2.5.7",
  "files": {
    "a.go": {"content_hash": "2222222222222222", "chunk_count": 2, "segment_id": "seg-1"},
    "b.go": {"content_hash": "bbbbbbbbbbbbbbbb", "chunk_count": 1, "segment_id": "seg-1"},
    "extra.go": {"content_hash": "eeeeeeeeeeeeeeee", "chunk_count": 5, "segment_id": "seg-1"}
  },
  "counts": {"files": 3, "chunks": 8, "bytes": 300},
  "segments": [{"id": "seg-1", "chunks_checksum": "sum-1", "counts": {"files": 3, "chunks": 8, "bytes": 300}}],
  "tombstones": ["gone.go"],
  "created_at": "2026-12-11T01:02:03Z",
  "activated_at": "2026-12-11T01:02:04Z"
}`, rev))
	if len(longerRaw) <= len(shortRaw) {
		t.Fatalf("更长内容长度(%d)必须大于短内容(%d)", len(longerRaw), len(shortRaw))
	}
	if err := writeFileAtomic(path, longerRaw); err != nil {
		t.Fatalf("写入更长内容失败: %v", err)
	}
	wantLonger, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}
	gotLonger, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("读取更长内容失败: %v", err)
	}
	if !reflect.DeepEqual(gotLonger, wantLonger) {
		t.Fatalf("更长内容返回值与 legacy 不一致")
	}

	keys = cacheKeysAndCheckInvariant(t, store.manifests)
	if !slices.Equal(keys, []string{path}) {
		t.Fatalf("同键更新后表里应只有一条记录，实际 %v", keys)
	}
	if !bytes.Equal(cacheEntryRawCopy(store.manifests, path), longerRaw) {
		t.Fatalf("同键更新后表内字节应等于新内容")
	}
	store.manifests.mu.Lock()
	gotBytes := store.manifests.bytes
	store.manifests.mu.Unlock()
	if gotBytes != int64(len(longerRaw)) {
		t.Fatalf("同键更新后 bytes 应等于新内容长度 %d，实际 %d", len(longerRaw), gotBytes)
	}
}

func TestManifestCacheRemoveRevisionForgetsRecord(t *testing.T) {
	store := newCacheTestStore(t, manifestCacheBudget)
	manifest := twoSegmentManifest(t, store)
	path := manifestFilePath(store, manifest.Revision)

	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("读取后记录表应包含 %s", path)
	}
	if err := store.RemoveRevision(manifest.Revision); err != nil {
		t.Fatalf("RemoveRevision 失败: %v", err)
	}
	if cacheHasKey(t, store.manifests, path) {
		t.Fatalf("RemoveRevision 后记录表不应再保留 %s", path)
	}
}

func TestManifestCacheResolveUsableMatchesBaseline(t *testing.T) {
	setup := func(t *testing.T) *Store {
		t.Helper()
		store := newCacheTestStore(t, manifestCacheBudget)
		prevSum := makeSegmentDir(t, store, "seg-prev")
		activeSum := makeSegmentDir(t, store, "seg-active")
		now := time.Now().UTC()
		writeManifestFile(t, store, &Manifest{
			SchemaVersion: ManifestSchemaV2,
			EngineID:      "local-hybrid", EngineVersion: "stage4",
			Revision: "rev-prev", ChunkerID: "default", ChunkerVersion: "8",
			LexicalEngine: "bleve", LexicalVersion: "v2.5.7",
			Files:     map[string]FileEntry{"p.go": {ContentHash: "hp", ChunkCount: 1, SegmentID: "seg-prev"}},
			Counts:    Counts{Files: 1, Chunks: 1, Bytes: 10},
			Segments:  []SegmentRef{{ID: "seg-prev", ChunksChecksum: prevSum, Counts: Counts{Files: 1, Chunks: 1, Bytes: 10}}},
			CreatedAt: now, ActivatedAt: now,
		})
		writeManifestFile(t, store, &Manifest{
			SchemaVersion: ManifestSchemaV2,
			EngineID:      "local-hybrid", EngineVersion: "stage4",
			Revision: "rev-active", PreviousRevision: "rev-prev",
			ChunkerID: "default", ChunkerVersion: "8",
			LexicalEngine: "bleve", LexicalVersion: "v2.5.7",
			Files:     map[string]FileEntry{"a.go": {ContentHash: "ha", ChunkCount: 1, SegmentID: "seg-active"}},
			Counts:    Counts{Files: 1, Chunks: 1, Bytes: 10},
			Segments:  []SegmentRef{{ID: "seg-active", ChunksChecksum: activeSum, Counts: Counts{Files: 1, Chunks: 1, Bytes: 10}}},
			CreatedAt: now, ActivatedAt: now,
		})
		if err := writeFileAtomic(filepath.Join(store.root, activeFileName), mustJSON(activePointer{Revision: "rev-active"})); err != nil {
			t.Fatalf("写 active.json 失败: %v", err)
		}
		m, skipped, err := store.ResolveUsable()
		if err != nil || m == nil || m.Revision != "rev-active" || len(skipped) != 0 {
			t.Fatalf("初始 ResolveUsable 应返回 rev-active: m=%v skipped=%v err=%v", m, skipped, err)
		}
		if _, err := store.LoadManifest("rev-active"); err != nil {
			t.Fatalf("预热 rev-active 失败: %v", err)
		}
		if _, err := store.LoadManifest("rev-prev"); err != nil {
			t.Fatalf("预热 rev-prev 失败: %v", err)
		}
		if !cacheHasKey(t, store.manifests, manifestFilePath(store, "rev-active")) ||
			!cacheHasKey(t, store.manifests, manifestFilePath(store, "rev-prev")) {
			t.Fatalf("预热后两个 revision 都应在记录表中")
		}
		return store
	}

	t.Run("corrupted_active_segment_falls_back_to_previous", func(t *testing.T) {
		store := setup(t)
		chunksPath := filepath.Join(store.SegmentPathFor("seg-active"), ChunksFileName)
		if err := os.WriteFile(chunksPath, []byte("corrupted-chunks\n"), 0o600); err != nil {
			t.Fatalf("破坏 chunks.jsonl 失败: %v", err)
		}
		m, skipped, err := store.ResolveUsable()
		if err != nil {
			t.Fatalf("分段损坏时应回退到 previous，实际错误: %v", err)
		}
		if m == nil || m.Revision != "rev-prev" {
			t.Fatalf("应返回 rev-prev，实际 %v", m)
		}
		if !slices.Equal(skipped, []string{"rev-active"}) {
			t.Fatalf("被跳过清单应为 [rev-active]，实际 %v", skipped)
		}
		cacheKeysAndCheckInvariant(t, store.manifests)
	})

	t.Run("corrupted_active_manifest_returns_no_usable", func(t *testing.T) {
		store := setup(t)
		activePath := manifestFilePath(store, "rev-active")
		if err := writeFileAtomic(activePath, []byte(`{"schema_version": 2, broken`)); err != nil {
			t.Fatalf("破坏 active manifest 失败: %v", err)
		}
		m, skipped, err := store.ResolveUsable()
		if err != ErrNoUsableRevision {
			t.Fatalf("active manifest 不可读时应返回 ErrNoUsableRevision，实际 %v", err)
		}
		if m != nil {
			t.Fatalf("active manifest 不可读时返回值应为 nil，实际 %+v", m)
		}
		if !slices.Equal(skipped, []string{"rev-active"}) {
			t.Fatalf("被跳过清单应为 [rev-active]，实际 %v", skipped)
		}
		if cacheHasKey(t, store.manifests, activePath) {
			t.Fatalf("active manifest 损坏后不应保留旧记录")
		}
	})
}

type loadResult struct {
	manifest *Manifest
	err      error
}

func testWaitDeadline(t *testing.T) time.Time {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return deadline
		}
		margin := 30 * time.Second
		if remaining < 60*time.Second {
			margin = remaining / 2
		}
		return deadline.Add(-margin)
	}
	return time.Now().Add(2 * time.Minute)
}

func waitBarrier(t *testing.T, ch <-chan struct{}, deadline time.Time, label string) {
	t.Helper()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("等待 %s 超时", label)
	}
}

func waitLoadResult(t *testing.T, ch <-chan loadResult, deadline time.Time, label string) loadResult {
	t.Helper()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case res := <-ch:
		return res
	case <-timer.C:
		t.Fatalf("等待 %s 返回超时", label)
		return loadResult{}
	}
}

func cacheEntryRawCopy(cache *manifestCache, path string) []byte {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if entry := cache.entries[path]; entry != nil {
		return append([]byte(nil), entry.raw...)
	}
	return nil
}

func TestManifestCacheLateWriterDoesNotServeStaleContent(t *testing.T) {
	deadline := testWaitDeadline(t)
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-late-writer"
	oldRaw := sampleV2ManifestJSON(rev, "1111111111111111")
	newRaw := sampleV2ManifestJSON(rev, "2222222222222222")
	path := writeRawManifest(t, store, rev, oldRaw)

	wantOld, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest(OLD) 失败: %v", err)
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var closeOnce sync.Once
	releaseOnce := func() { closeOnce.Do(func() { close(release) }) }
	defer releaseOnce()

	var enterOnce sync.Once
	barrierUnmarshal := func(data []byte, v any) error {
		enterOnce.Do(func() {
			entered <- struct{}{}
			<-release
		})
		return json.Unmarshal(data, v)
	}

	doneA := make(chan loadResult, 1)
	go func() {
		m, err := store.loadManifest(rev, barrierUnmarshal)
		doneA <- loadResult{manifest: m, err: err}
	}()

	waitBarrier(t, entered, deadline, "甲进入解码屏障")

	if err := writeFileAtomic(path, newRaw); err != nil {
		t.Fatalf("替换为 NEW 失败: %v", err)
	}
	wantNew, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest(NEW) 失败: %v", err)
	}

	gotMain, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("主 goroutine 读取 NEW 失败: %v", err)
	}
	if !reflect.DeepEqual(gotMain, wantNew) {
		t.Fatalf("主 goroutine 应返回 NEW")
	}
	if !bytes.Equal(cacheEntryRawCopy(store.manifests, path), newRaw) {
		t.Fatalf("记录表里的字节应为 NEW")
	}
	cacheKeysAndCheckInvariant(t, store.manifests)

	releaseOnce()
	resA := waitLoadResult(t, doneA, deadline, "甲")
	if resA.err != nil {
		t.Fatalf("甲不应失败: %v", resA.err)
	}
	if !reflect.DeepEqual(resA.manifest, wantOld) {
		t.Fatalf("甲应返回它读到的 OLD")
	}
	if !bytes.Equal(cacheEntryRawCopy(store.manifests, path), oldRaw) {
		t.Fatalf("甲返回后记录表里的字节应被回写为 OLD")
	}
	cacheKeysAndCheckInvariant(t, store.manifests)

	gotAfter, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("甲结束后读取失败: %v", err)
	}
	if !reflect.DeepEqual(gotAfter, wantNew) {
		t.Fatalf("甲晚写回 OLD 后，后续读取仍必须返回 NEW")
	}
	cacheKeysAndCheckInvariant(t, store.manifests)
}

func TestManifestCacheLateWriterAfterRemove(t *testing.T) {
	deadline := testWaitDeadline(t)
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-late-remove"
	segSum := makeSegmentDir(t, store, "seg-rm")
	now := time.Now().UTC()
	writeManifestFile(t, store, &Manifest{
		SchemaVersion: ManifestSchemaV2,
		EngineID:      "local-hybrid", EngineVersion: "stage4",
		Revision: rev, ChunkerID: "default", ChunkerVersion: "8",
		LexicalEngine: "bleve", LexicalVersion: "v2.5.7",
		Files:     map[string]FileEntry{"a.go": {ContentHash: "ha", ChunkCount: 1, SegmentID: "seg-rm"}},
		Counts:    Counts{Files: 1, Chunks: 1, Bytes: 10},
		Segments:  []SegmentRef{{ID: "seg-rm", ChunksChecksum: segSum, Counts: Counts{Files: 1, Chunks: 1, Bytes: 10}}},
		CreatedAt: now, ActivatedAt: now,
	})
	path := manifestFilePath(store, rev)
	origRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取原始 manifest 字节失败: %v", err)
	}
	wantOrig, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest 失败: %v", err)
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var closeOnce sync.Once
	releaseOnce := func() { closeOnce.Do(func() { close(release) }) }
	defer releaseOnce()

	var enterOnce sync.Once
	barrierUnmarshal := func(data []byte, v any) error {
		enterOnce.Do(func() {
			entered <- struct{}{}
			<-release
		})
		return json.Unmarshal(data, v)
	}

	doneA := make(chan loadResult, 1)
	go func() {
		m, err := store.loadManifest(rev, barrierUnmarshal)
		doneA <- loadResult{manifest: m, err: err}
	}()

	waitBarrier(t, entered, deadline, "甲进入解码屏障")
	if err := store.RemoveRevision(rev); err != nil {
		t.Fatalf("RemoveRevision 失败: %v", err)
	}
	if cacheHasKey(t, store.manifests, path) {
		t.Fatalf("RemoveRevision 后记录表不应包含 %s", path)
	}

	releaseOnce()
	resA := waitLoadResult(t, doneA, deadline, "甲")
	if resA.err != nil {
		t.Fatalf("甲不应失败: %v", resA.err)
	}
	if !reflect.DeepEqual(resA.manifest, wantOrig) {
		t.Fatalf("甲应正常返回它读到的内容")
	}
	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("甲返回后记录表应包含其回填的 %s", path)
	}
	if !bytes.Equal(cacheEntryRawCopy(store.manifests, path), origRaw) {
		t.Fatalf("甲返回后记录表里的字节应等于甲读到的原始内容")
	}

	gotAfter, err := store.LoadManifest(rev)
	if gotAfter != nil || !os.IsNotExist(err) {
		t.Fatalf("删除后读取应返回 os.IsNotExist，实际 manifest=%v err=%v", gotAfter, err)
	}
	if cacheHasKey(t, store.manifests, path) {
		t.Fatalf("文件不存在失败后记录表不应保留 %s", path)
	}
}

func TestManifestCacheLateFailureDoesNotBreakLaterLoads(t *testing.T) {
	deadline := testWaitDeadline(t)
	store := newCacheTestStore(t, manifestCacheBudget)
	const rev = "rev-late-fail"
	oldRaw := sampleV2ManifestJSON(rev, "1111111111111111")
	newRaw := sampleV2ManifestJSON(rev, "2222222222222222")
	path := writeRawManifest(t, store, rev, oldRaw)

	if _, err := store.LoadManifest(rev); err != nil {
		t.Fatalf("预热 OLD 失败: %v", err)
	}
	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("预热后记录表应包含 OLD")
	}

	// 换为 NEW，确保乙不会命中表内 OLD 而进入解码函数。
	if err := writeFileAtomic(path, newRaw); err != nil {
		t.Fatalf("替换为 NEW 失败: %v", err)
	}
	wantNew, err := legacyLoadManifest(store, rev)
	if err != nil {
		t.Fatalf("legacyLoadManifest(NEW) 失败: %v", err)
	}

	sentinelErr := errors.New("injected decode failure")
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var closeOnce sync.Once
	releaseOnce := func() { closeOnce.Do(func() { close(release) }) }
	defer releaseOnce()

	var enterOnce sync.Once
	failBarrierUnmarshal := func(data []byte, v any) error {
		enterOnce.Do(func() {
			entered <- struct{}{}
			<-release
		})
		return sentinelErr
	}

	doneB := make(chan loadResult, 1)
	go func() {
		m, err := store.loadManifest(rev, failBarrierUnmarshal)
		doneB <- loadResult{manifest: m, err: err}
	}()

	waitBarrier(t, entered, deadline, "乙进入失败屏障")

	gotMain, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("主 goroutine 读取 NEW 失败: %v", err)
	}
	if !reflect.DeepEqual(gotMain, wantNew) {
		t.Fatalf("主 goroutine 应返回 NEW")
	}
	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("主 goroutine 读取后 NEW 应进入记录表")
	}
	if !bytes.Equal(cacheEntryRawCopy(store.manifests, path), newRaw) {
		t.Fatalf("主 goroutine 读取后记录表里的字节应等于 NEW")
	}

	releaseOnce()
	resB := waitLoadResult(t, doneB, deadline, "乙")
	if resB.manifest != nil || resB.err != sentinelErr {
		t.Fatalf("乙应返回固定错误: manifest=%v err=%v", resB.manifest, resB.err)
	}
	if cacheHasKey(t, store.manifests, path) {
		t.Fatalf("乙失败后应删除记录表中的条目")
	}

	gotAfter, err := store.LoadManifest(rev)
	if err != nil {
		t.Fatalf("乙失败后再次读取失败: %v", err)
	}
	if !reflect.DeepEqual(gotAfter, wantNew) {
		t.Fatalf("乙失败后再次读取仍应返回 NEW")
	}
	if !cacheHasKey(t, store.manifests, path) {
		t.Fatalf("再次读取后 NEW 应重新进入记录表")
	}
	if !bytes.Equal(cacheEntryRawCopy(store.manifests, path), newRaw) {
		t.Fatalf("再次读取后记录表里的字节应等于 NEW")
	}
}

func TestManifestCacheConcurrentLoads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上改名覆盖正被读取的文件会短暂失败，与并发缓存逻辑无关")
	}
	deadline := testWaitDeadline(t)

	store := newCacheTestStore(t, manifestCacheBudget)
	revs := []string{"rev-0", "rev-1", "rev-2", "rev-3", "rev-4", "rev-5"}
	rawA1 := sampleV2ManifestJSON("rev-0", "aaaaaaaaaaaaaaaa")
	rawA2 := sampleV2ManifestJSON("rev-0", "bbbbbbbbbbbbbbbb")
	path0 := writeRawManifest(t, store, "rev-0", rawA1)
	wantA1, err := legacyLoadManifest(store, "rev-0")
	if err != nil {
		t.Fatalf("legacyLoadManifest(A1) 失败: %v", err)
	}
	if err := writeFileAtomic(path0, rawA2); err != nil {
		t.Fatalf("写入 A2 失败: %v", err)
	}
	wantA2, err := legacyLoadManifest(store, "rev-0")
	if err != nil {
		t.Fatalf("legacyLoadManifest(A2) 失败: %v", err)
	}
	if err := writeFileAtomic(path0, rawA1); err != nil {
		t.Fatalf("还原 A1 失败: %v", err)
	}

	expected := make(map[string]*Manifest, len(revs))
	var fileSize int64 = int64(len(rawA1))
	for i := 1; i < len(revs); i++ {
		raw := sampleV2ManifestJSON(revs[i], fmt.Sprintf("%016d", i))
		writeRawManifest(t, store, revs[i], raw)
		m, err := legacyLoadManifest(store, revs[i])
		if err != nil {
			t.Fatalf("legacyLoadManifest(%s) 失败: %v", revs[i], err)
		}
		expected[revs[i]] = m
	}

	// 预算只容得下 3 份，6 个 revision 并发轮读必定持续触发淘汰。
	store.manifests = &manifestCache{budget: 3*fileSize + 1}

	stopWriter := make(chan struct{})
	firstA1Seen := make(chan struct{})
	wroteA2 := make(chan struct{})
	firstA2Seen := make(chan struct{})
	wroteA1Again := make(chan struct{})
	firstA1AfterA2Seen := make(chan struct{})
	wroteThird := make(chan struct{})
	writerExited := make(chan struct{})
	var a1Once, a2Once, a1AfterA2Once sync.Once
	var a1Rewritten atomic.Bool
	var replacements atomic.Int64

	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		defer close(writerExited)
		// 依次推进 A1 -> A2 -> A1 -> A2 至少 3 次替换并确保读者依次观测到 A1、A2、回切后的 A1，
		// 之后持续无等待地来回替换直到全部读者结束。
		select {
		case <-firstA1Seen:
		case <-stopWriter:
			return
		}
		if err := writeFileAtomic(path0, rawA2); err != nil {
			t.Errorf("并发替换 rev-0 为 A2 失败: %v", err)
			return
		}
		replacements.Add(1)
		close(wroteA2)

		select {
		case <-firstA2Seen:
		case <-stopWriter:
			return
		}
		if err := writeFileAtomic(path0, rawA1); err != nil {
			t.Errorf("并发替换 rev-0 回 A1 失败: %v", err)
			return
		}
		replacements.Add(1)
		a1Rewritten.Store(true)
		close(wroteA1Again)

		select {
		case <-firstA1AfterA2Seen:
		case <-stopWriter:
			return
		}
		if err := writeFileAtomic(path0, rawA2); err != nil {
			t.Errorf("并发第 3 次替换 rev-0 为 A2 失败: %v", err)
			return
		}
		replacements.Add(1)
		close(wroteThird)

		useA2 := false
		for {
			select {
			case <-stopWriter:
				return
			default:
			}
			raw := rawA1
			if useA2 {
				raw = rawA2
			}
			if err := writeFileAtomic(path0, raw); err != nil {
				t.Errorf("并发替换 rev-0 失败: %v", err)
				return
			}
			replacements.Add(1)
			useA2 = !useA2
		}
	}()

	waitStage := func(ch <-chan struct{}, deadline time.Time, worker int, stage string) bool {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		select {
		case <-ch:
			return true
		case <-writerExited:
			return true
		case <-timer.C:
			t.Errorf("worker=%d 等待 %s 超时", worker, stage)
			return false
		}
	}

	var seenA1, seenA2, seenA1AfterA2 atomic.Int64
	var seenByRev [6]atomic.Int64
	var readersWG sync.WaitGroup
	for worker := range 8 {
		readersWG.Add(1)
		go func(start int) {
			defer readersWG.Done()
			for i := range 300 {
				switch i {
				case 100:
					if !waitStage(wroteA2, deadline, start, "写入 A2") {
						return
					}
				case 200:
					if !waitStage(wroteA1Again, deadline, start, "回写 A1") {
						return
					}
				case 250:
					if !waitStage(wroteThird, deadline, start, "第 3 次替换") {
						return
					}
				}
				revIdx := (start + i) % len(revs)
				rev := revs[revIdx]
				rewritten := a1Rewritten.Load()
				m, err := store.LoadManifest(rev)
				if err != nil {
					t.Errorf("worker=%d iter=%d LoadManifest(%s) 失败: %v", start, i, rev, err)
					return
				}
				seenByRev[revIdx].Add(1)
				if rev == "rev-0" {
					switch {
					case reflect.DeepEqual(m, wantA1):
						seenA1.Add(1)
						a1Once.Do(func() { close(firstA1Seen) })
						if rewritten {
							seenA1AfterA2.Add(1)
							a1AfterA2Once.Do(func() { close(firstA1AfterA2Seen) })
						}
					case reflect.DeepEqual(m, wantA2):
						seenA2.Add(1)
						a2Once.Do(func() { close(firstA2Seen) })
					default:
						t.Errorf("worker=%d iter=%d rev-0 结果既不等于 A1 也不等于 A2", start, i)
						return
					}
				} else if !reflect.DeepEqual(m, expected[rev]) {
					t.Errorf("worker=%d iter=%d %s 结果与预期不一致", start, i, rev)
					return
				}
				// 随手修改返回对象的容器，验证并发下拷贝互不影响。
				m.Files["__concurrent_mutated__.go"] = FileEntry{ContentHash: "mutated", ChunkCount: 1}
				delete(m.Files, "a.go")
				m.Tombstones[0] = "concurrent-mutated.go"
			}
		}(worker)
	}

	readersWG.Wait()
	close(stopWriter)
	writerWG.Wait()

	if reps := replacements.Load(); reps < 3 {
		t.Fatalf("写 goroutine 完成替换次数应不少于 3，实际 %d", reps)
	}
	if seenA1.Load() == 0 || seenA2.Load() == 0 || seenA1AfterA2.Load() == 0 {
		t.Fatalf("rev-0 必须依次读到 A1、A2 及回切后的 A1: seenA1=%d seenA2=%d seenA1AfterA2=%d",
			seenA1.Load(), seenA2.Load(), seenA1AfterA2.Load())
	}
	for i, rev := range revs {
		if seenByRev[i].Load() == 0 {
			t.Fatalf("%s 未被成功读到", rev)
		}
	}
	keys := cacheKeysAndCheckInvariant(t, store.manifests)
	if len(keys) > 3 {
		t.Fatalf("记录表条数不应超过 3，实际 %d (%v)", len(keys), keys)
	}

	// 确定性检查：表满时依次读 6 个 revision，每个新键都能入表且表内条数始终不超过 3。
	for _, rev := range revs {
		if _, err := store.LoadManifest(rev); err != nil {
			t.Fatalf("收尾顺序读取 %s 失败: %v", rev, err)
		}
		keys := cacheKeysAndCheckInvariant(t, store.manifests)
		if len(keys) > 3 {
			t.Fatalf("顺序读取 %s 后记录表条数不应超过 3，实际 %d (%v)", rev, len(keys), keys)
		}
		if !slices.Contains(keys, manifestFilePath(store, rev)) {
			t.Fatalf("顺序读取 %s 后该键应进入记录表，实际键=%v", rev, keys)
		}
	}
}
