package scnet

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"testing"
)

func TestDecompressResponseGzip(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	resp := &http.Response{
		Body:   io.NopCloser(bytes.NewReader(buf.Bytes())),
		Header: http.Header{"Content-Encoding": {"gzip"}},
	}
	if err := decompressResponse(resp); err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("body=%q", got)
	}
	if !resp.Uncompressed {
		t.Fatal("Uncompressed 未置位")
	}
}

func TestDecompressResponseDeflate(t *testing.T) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	resp := &http.Response{
		Body:   io.NopCloser(bytes.NewReader(buf.Bytes())),
		Header: http.Header{"Content-Encoding": {"deflate"}},
	}
	if err := decompressResponse(resp); err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("body=%q", got)
	}
}

func TestDecompressResponseIdentity(t *testing.T) {
	resp := &http.Response{
		Body:   io.NopCloser(bytes.NewReader([]byte("raw"))),
		Header: http.Header{},
	}
	if err := decompressResponse(resp); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "raw" {
		t.Fatalf("body=%q", got)
	}
}
