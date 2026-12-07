package client

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func streamClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600)
	cl, err := New(Config{ServerURL: ts.URL, Token: "btk_x_tok", CAPath: ca, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

func TestUploadStreamsRawBody(t *testing.T) {
	big := bytes.Repeat([]byte("a"), 9<<20) // Do 의 8MiB 응답 제한과 무관하게 올릴 수 있다
	cl := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.RequestURI() != "/v1/attachments?name=a.txt" || r.ContentLength != int64(len(big)) || len(b) != len(big) ||
			r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("X-Baton-Session") != "k" || r.Header.Get("Authorization") != "Bearer btk_x_tok" {
			t.Errorf("요청: %s %s cl=%d len=%d", r.Method, r.URL.RequestURI(), r.ContentLength, len(b))
		}
		w.WriteHeader(201)
		w.Write([]byte(`{"id":"A1"}`))
	})
	var out struct{ ID string }
	if err := cl.Upload(context.Background(), "/v1/attachments?name=a.txt", "k", bytes.NewReader(big), int64(len(big)), &out); err != nil || out.ID != "A1" {
		t.Fatalf("%v %+v", err, out)
	}
}

func TestUploadEmptyAndErrors(t *testing.T) {
	cl := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") == "empty" {
			if r.ContentLength != 0 {
				t.Errorf("빈 본문 Content-Length=%d", r.ContentLength)
			}
			w.WriteHeader(201)
			w.Write([]byte(`{"id":"E"}`))
			return
		}
		w.WriteHeader(422)
		w.Write([]byte(`{"error":"dlp_blocked","message":"토큰"}`))
	})
	var out struct{ ID string }
	if err := cl.Upload(context.Background(), "/up?name=empty", "k", strings.NewReader(""), 0, &out); err != nil || out.ID != "E" {
		t.Fatalf("%v %+v", err, out)
	}
	err := cl.Upload(context.Background(), "/up?name=x", "k", strings.NewReader("x"), 1, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 422 || ae.Code != "dlp_blocked" {
		t.Fatalf("%v", err)
	}
}

func TestDownload(t *testing.T) {
	cl := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Write([]byte("0123456789"))
		case "/gone":
			w.WriteHeader(410)
			w.Write([]byte(`{"error":"attachment_expired"}`))
		case "/plain404":
			http.NotFound(w, r)
		}
	})
	var buf bytes.Buffer
	if n, err := cl.Download(context.Background(), "/ok", "k", &buf, 10); err != nil || n != 10 || buf.String() != "0123456789" {
		t.Fatalf("%d %v %q", n, err, buf.String())
	}
	buf.Reset()
	if _, err := cl.Download(context.Background(), "/ok", "k", &buf, 9); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("상한 초과: %v", err)
	}
	buf.Reset()
	_, err := cl.Download(context.Background(), "/gone", "k", &buf, 10)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 410 || ae.Code != "attachment_expired" || buf.Len() != 0 {
		t.Fatalf("%v %q", err, buf.String())
	}
	_, err = cl.Download(context.Background(), "/plain404", "k", &buf, 10)
	if !errors.As(err, &ae) || ae.Status != 404 || ae.Code != "Not Found" {
		t.Fatalf("JSON 아닌 404: %v", err)
	}
}

func TestRegisterFeaturesIncludeFiles(t *testing.T) {
	if len(Features) != 2 || Features[0] != "rooms" || Features[1] != "files" {
		t.Fatalf("%v", Features)
	}
}
