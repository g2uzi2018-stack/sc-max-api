package scnet

import (
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// decompressReadCloser 把解压器和原始响应体一起关闭。
type decompressReadCloser struct {
	io.Reader
	inner io.ReadCloser
}

func (d *decompressReadCloser) Close() error {
	if c, ok := d.Reader.(io.Closer); ok {
		_ = c.Close()
	}
	return d.inner.Close()
}

// decompressResponse 按 Content-Encoding 解压 gzip / deflate。
//
// 官方 Node fetch（undici）会自动解压 gzip/deflate；Go 在显式声明
// Accept-Encoding 后不会自动处理，因此这里做等价解压。
func decompressResponse(resp *http.Response) error {
	if resp == nil || resp.Body == nil {
		return nil
	}
	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch {
	case enc == "", enc == "identity":
		return nil
	case strings.Contains(enc, "gzip"):
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return fmt.Errorf("gzip 解压失败: %w", err)
		}
		resp.Body = &decompressReadCloser{Reader: zr, inner: resp.Body}
	case strings.Contains(enc, "deflate"):
		zr, err := zlib.NewReader(resp.Body)
		if err != nil {
			return fmt.Errorf("deflate 解压失败: %w", err)
		}
		resp.Body = &decompressReadCloser{Reader: zr, inner: resp.Body}
	default:
		// br 等未协商的编码保持原样。
		return nil
	}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.Uncompressed = true
	return nil
}
