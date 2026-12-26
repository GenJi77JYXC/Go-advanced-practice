package downloader

import (
	"encoding/json"
	"os"
	"sync/atomic"
)

// 返回 targetPath + ".meta.json"
func MetaPath(targetPath string) string {
	return targetPath + ".meta.json"
}

// 把内存里的分片进度，无竞态、不写坏地持久化到硬盘上的 .meta.json 文件
func SaveMeta(metaPath string, url string, totalSize int64, chunks []Chunk) error {
	snapshot := make([]Chunk, len(chunks))
	for i := range chunks {
		snapshot[i] = Chunk{
			Index:   chunks[i].Index,
			Start:   chunks[i].Start,
			End:     chunks[i].End,
			Written: atomic.LoadInt64(&chunks[i].Written),
		}
	}

	meta := FileMeta{URL: url, TotalSize: totalSize, Chunks: snapshot}

	b, err := json.MarshalIndent(meta, "", " ")
	if err != nil {
		return err
	}

	temPath := metaPath + ".tmp"
	err = os.WriteFile(temPath, b, 0644)
	if err != nil {
		return err
	}
	err = os.Rename(temPath, metaPath)
	if err != nil {
		_ = os.Remove(temPath)
		return err
	}

	return nil
}

func LoadMeta(metaPath, partPath, url string, totalSize int64) (*FileMeta, bool) {
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, false
	}
	var meta FileMeta
	err = json.Unmarshal(data, &meta)
	if err != nil {
		return nil, false
	}

	if meta.URL != url || meta.TotalSize != totalSize || totalSize <= 0 || len(meta.Chunks) == 0 {
		return nil, false
	}

	stat, err := os.Stat(partPath)
	if err != nil || stat.IsDir() || stat.Size() != totalSize {
		return nil, false
	}

	var expectedStart int64
	for _, c := range meta.Chunks {
		if c.Start != expectedStart || c.End < c.Start || c.End >= totalSize {
			return nil, false
		}
		chunkLen := c.End - c.Start + 1
		if c.Written < 0 || c.Written > chunkLen {
			return nil, false
		}
		expectedStart = c.End + 1
	}
	if expectedStart != totalSize {
		return nil, false
	}
	return &meta, true
}
