package fetch

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"strings"
)

// unpack undoes a Content-Encoding that the server used without being asked.
func unpack(encoding string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "gzip", "x-gzip":
		return gzip.NewReader(in)
	case "deflate":
		// The word means zlib, but some servers send bare deflate.
		b := bufio.NewReader(in)
		head, err := b.Peek(2)
		if err == nil && head[0]&0x0f == 8 && (int(head[0])<<8|int(head[1]))%31 == 0 {
			return zlib.NewReader(b)
		}
		return flate.NewReader(b), nil
	case "br", "zstd", "compress":
		return nil, fmt.Errorf("the server compressed the page with %q, which is not supported", encoding)
	}
	return in, nil
}
