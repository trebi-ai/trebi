package artifacts

import (
	"encoding/json"
	"time"
)

// Limits of a dataset.
const (
	// MaxDataFileBytes is the size of one data file at most.
	MaxDataFileBytes = 128 << 20
	// IndexVersion is the value of DatasetIndex.V.
	IndexVersion = 1
	// HeadRows and HeadBytes limit DatasetIndex.Head.
	HeadRows  = 200
	HeadBytes = 64 << 10
)

// Dataset is one dataset of an artifact.
type Dataset struct {
	Name     string     `json:"name"`
	Version  int        `json:"version"`
	Rows     int64      `json:"rows"`
	Bytes    int64      `json:"bytes"`
	Files    int        `json:"files"`
	AsOf     *time.Time `json:"as_of"`
	Error    string     `json:"error,omitempty"`
	Source   string     `json:"source,omitempty"`
	Refresh  string     `json:"refresh,omitempty"`
	Writable bool       `json:"writable"`
}

// DatasetVersion is one version of a dataset.
type DatasetVersion struct {
	ArtifactID string            `json:"artifact_id"`
	Name       string            `json:"name"`
	Version    int               `json:"version"`
	Reason     string            `json:"reason"`
	Actor      string            `json:"actor,omitempty"`
	Inputs     map[string]string `json:"inputs,omitempty"`
	Rows       int64             `json:"rows"`
	Bytes      int64             `json:"bytes"`
	Warnings   []string          `json:"warnings,omitempty"`
	Error      string            `json:"error,omitempty"`
	TookMS     int64             `json:"took_ms"`
	CreatedAt  time.Time         `json:"created_at"`
}

// DatasetIndex is the file _dataset.json of one data version. A reader that
// holds an index reads the files that it lists, because a file never changes.
type DatasetIndex struct {
	V         int         `json:"v"`
	Version   int         `json:"version"`
	AsOf      time.Time   `json:"as_of"`
	Rows      int64       `json:"rows"`
	Schema    Schema      `json:"schema"`
	Partition []string    `json:"partition,omitempty"`
	Sort      []string    `json:"sort,omitempty"`
	Files     []IndexFile `json:"files"`
	Head      [][]any     `json:"head"`
}

// IndexFile is one data file of an index. Path is relative to the dataset.
type IndexFile struct {
	Path   string         `json:"path"`
	SHA256 string         `json:"sha256"`
	Rows   int64          `json:"rows"`
	Bytes  int64          `json:"bytes"`
	Min    map[string]any `json:"min,omitempty"`
	Max    map[string]any `json:"max,omitempty"`
}

// SetHead keeps the first rows, in schema order. It stops at HeadRows rows or
// when the JSON of the head would pass HeadBytes.
func (i *DatasetIndex) SetHead(rows [][]any) error {
	head := make([][]any, 0, min(len(rows), HeadRows))
	size := 2 // the brackets
	for _, r := range rows[:min(len(rows), HeadRows)] {
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if size+len(raw)+1 > HeadBytes {
			break
		}
		size += len(raw) + 1
		head = append(head, r)
	}
	i.Head = head
	return nil
}
