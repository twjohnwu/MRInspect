package evalfile

import (
	"fmt"
	"io"
	"os"
)

// ReadBounded reads path, refusing a file larger than limit bytes without
// holding more than one byte past the limit. Open and read errors are
// returned as is, so the caller can add its own context.
func ReadBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return data, nil
}
