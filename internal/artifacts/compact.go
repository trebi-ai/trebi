package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"time"
)

// Limits of a compaction.
const (
	compactMinFiles   = 4
	compactSmallBytes = 8 << 20
)

// CompactStats counts what one Compact merged.
type CompactStats struct {
	Datasets int // datasets that got a new data version
	Merged   int // small files that the new versions replace
}

// Compact merges the small files of each dataset. A partition with four or
// more files under 8 MB gets one run of sorted files of at most 128 MB. Each
// dataset that changes gets a data version with the reason compact and the
// same rows. The time of the data stays.
func (s *Service) Compact(ctx context.Context, now time.Time) (CompactStats, error) {
	var st CompactStats
	type key struct{ id, name string }
	var keys []key
	rows, err := s.st.DB().QueryContext(ctx, `SELECT artifact_id, name FROM artifact_datasets WHERE version > 0`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.id, &k.name); err != nil {
			_ = rows.Close()
			return st, err
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return st, err
	}
	for _, k := range keys {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		merged, err := s.compactOne(ctx, k.id, k.name, now)
		if err != nil {
			s.log.WarnContext(ctx, "artifacts.compact", "artifact_id", k.id, "dataset", k.name, "err", err)
			continue
		}
		if merged > 0 {
			st.Datasets++
			st.Merged += merged
		}
	}
	return st, nil
}

// compactOne merges the small files of one dataset and returns how many files
// it replaced. A write that comes first makes it return 0.
func (s *Service) compactOne(ctx context.Context, id, name string, now time.Time) (int, error) {
	defer s.dsLocks.lock(id + "|" + name)()
	a, err := s.Get(ctx, id)
	if err != nil {
		return 0, err
	}
	cur, headSHA, err := s.dataHead(ctx, id, name)
	if err != nil || cur == 0 {
		return 0, err
	}
	prev, err := s.loadIndex(headSHA)
	if err != nil {
		return 0, err
	}
	next, drop, err := s.planCompact(ctx, prev)
	if err != nil || len(drop) == 0 {
		return 0, err
	}
	var bytesTotal int64
	for _, f := range next.Files {
		next.Rows += f.Rows
		bytesTotal += f.Bytes
	}
	if next.Rows != prev.Rows {
		return 0, fmt.Errorf("compaction changed the rows from %d to %d", prev.Rows, next.Rows)
	}
	sortFiles(next.Files, firstOf(prev.Sort))
	if err := s.indexHead(ctx, &next); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return 0, err
	}
	sha, _, err := s.blobs.Put(bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	dv := DatasetVersion{ArtifactID: id, Name: name, Version: next.Version, Reason: ReasonCompact, Actor: ReasonCompact,
		Rows: next.Rows, Bytes: bytesTotal, TookMS: time.Since(now).Milliseconds(), CreatedAt: s.now().Truncate(time.Second)}
	err = s.commitData(ctx, dataCommit{a: a, dv: dv, cur: cur, indexSHA: sha, files: next.Files, asOf: prev.AsOf})
	if err != nil {
		return 0, err
	}
	s.log.InfoContext(ctx, "artifact.compacted", "artifact_id", id, "dataset", name, "data_version", dv.Version,
		"rows", dv.Rows, "merged", len(drop), "files", len(next.Files))
	return len(drop), nil
}

// planCompact merges the small files of each partition of prev. It returns the
// next index with the new files and the old files, and the files that it
// replaced. The rows, the head, and the version are for the caller to check.
func (s *Service) planCompact(ctx context.Context, prev DatasetIndex) (next DatasetIndex, drop []IndexFile, err error) {
	groups := map[string][]IndexFile{}
	for _, f := range prev.Files {
		if f.Bytes < compactSmallBytes {
			dir := path.Dir(f.Path)
			groups[dir] = append(groups[dir], f)
		}
	}
	next = DatasetIndex{V: IndexVersion, Version: prev.Version + 1, AsOf: prev.AsOf, Schema: prev.Schema, Sort: prev.Sort, Partition: prev.Partition, Files: []IndexFile{}}
	for _, dir := range slices.Sorted(maps.Keys(groups)) {
		small := groups[dir]
		if len(small) < compactMinFiles {
			continue
		}
		merged, err := s.mergePartition(ctx, prev, dir, small)
		if err != nil {
			return next, nil, err
		}
		drop = append(drop, small...)
		next.Files = append(next.Files, merged...)
	}
	for _, f := range prev.Files {
		if !slices.ContainsFunc(drop, func(d IndexFile) bool { return d.Path == f.Path }) {
			next.Files = append(next.Files, f)
		}
	}
	return next, drop, nil
}

// mergePartition reads the small files of one partition and writes their rows as
// sorted files. The new paths stay in the folder of the partition.
func (s *Service) mergePartition(ctx context.Context, idx DatasetIndex, dir string, small []IndexFile) ([]IndexFile, error) {
	var rows [][]string
	for _, f := range small {
		part, err := s.fileRows(ctx, f.SHA256, nil, 0, 0)
		if err != nil {
			return nil, err
		}
		for _, r := range part {
			row := make([]string, len(r))
			for i, v := range r {
				row[i] = valueText(v)
			}
			rows = append(rows, row)
		}
	}
	tmp, err := s.blobs.TempDir()
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }() // best effort; Prune sweeps what stays
	outs, err := WriteParquet(ctx, tmp, idx.Schema, rows, WriteOpts{Sort: firstOf(idx.Sort), PartitionAbove: math.MaxInt64})
	if err != nil {
		return nil, err
	}
	files := make([]IndexFile, 0, len(outs))
	for _, f := range outs {
		sha, size, err := s.blobs.Adopt(f.TmpPath)
		if err != nil {
			return nil, err
		}
		file := f.IndexFile(sha)
		file.Bytes = size
		if dir != "." {
			file.Path = dir + "/" + path.Base(file.Path)
		}
		files = append(files, file)
	}
	return files, nil
}

// valueText is the text of a value that ReadParquet returns. WriteParquet
// reads the same text back into the same value.
func valueText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return fmt.Sprint(v)
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}
