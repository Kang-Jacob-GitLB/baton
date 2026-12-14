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
	"time"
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

func TestRegisterFeaturesIncludeFilesLarge(t *testing.T) {
	if len(Features) != 3 || Features[0] != "rooms" || Features[1] != "files" || Features[2] != "files-large" {
		t.Fatalf("%v", Features)
	}
}

func TestUploadWithMethodHeadersAndRetryAfter(t *testing.T) {
	cl := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "PUT" || r.Header.Get("X-Chunk-SHA256") != "abc" || string(b) != "조각" || r.Header.Get("Content-Type") != "application/octet-stream" ||
			r.Header.Get("X-Baton-Session") != "k" {
			t.Errorf("요청: %s %v %q", r.Method, r.Header, b)
		}
		if r.URL.Path == "/busy" {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(429)
			w.Write([]byte(`{"error":"rate_limited","message":"바쁨"}`))
			return
		}
		w.Write([]byte(`{"index":3}`))
	})
	hdr := http.Header{}
	hdr.Set("X-Chunk-SHA256", "abc")
	body := []byte("조각")
	var out struct{ Index int }
	if err := cl.UploadWith(context.Background(), "PUT", "/v1/uploads/U/chunks/3", "k", bytes.NewReader(body), int64(len(body)), hdr, &out); err != nil || out.Index != 3 {
		t.Fatalf("%v %+v", err, out)
	}
	var ae *APIError
	err := cl.UploadWith(context.Background(), "PUT", "/busy", "k", bytes.NewReader(body), int64(len(body)), hdr, nil)
	if !errors.As(err, &ae) || ae.Status != 429 || ae.RetryAfter.Seconds() != 5 {
		t.Fatalf("429: %v %+v", err, ae)
	}
}

func TestDownloadRange(t *testing.T) {
	content := strings.Repeat("0123456789", 100)
	cl := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad":
			w.Header().Set("Content-Range", "bytes */1000")
			w.WriteHeader(416)
		default:
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader(content))
		}
	})
	ctx := context.Background()
	var buf bytes.Buffer
	var gotStatus int
	open := func(status int, h http.Header) (io.Writer, error) { gotStatus = status; return &buf, nil }
	// 처음부터: Range 를 보내지 않으므로 200.
	n, _, err := cl.DownloadRange(ctx, "/f", "k", 0, "", open, int64(len(content)))
	if err != nil || gotStatus != 200 || n != int64(len(content)) {
		t.Fatalf("200: n=%d status=%d %v", n, gotStatus, err)
	}
	// 이어 받기: 206 + Content-Range.
	buf.Reset()
	n, h, err := cl.DownloadRange(ctx, "/f", "k", 900, "", open, 100)
	if err != nil || gotStatus != 206 || n != 100 || buf.String() != content[900:] || h.Get("Content-Range") != "bytes 900-999/1000" {
		t.Fatalf("206: n=%d status=%d cr=%q %v", n, gotStatus, h.Get("Content-Range"), err)
	}
	// 기대 크기를 넘으면 ErrTooLarge.
	buf.Reset()
	if _, _, err := cl.DownloadRange(ctx, "/f", "k", 0, "", open, 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("한도: %v", err)
	}
	// 416 은 open 을 부르지 않고 APIError 와 헤더를 돌려준다.
	gotStatus = 0
	_, h, err = cl.DownloadRange(ctx, "/bad", "k", 5000, "", open, 10)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 416 || gotStatus != 0 || h.Get("Content-Range") != "bytes */1000" {
		t.Fatalf("416: %v status=%d %v", err, gotStatus, h)
	}
	// open 이 오류를 주면 본문을 읽지 않고 그대로 돌려준다.
	boom := errors.New("boom")
	if _, _, err := cl.DownloadRange(ctx, "/f", "k", 0, "", func(int, http.Header) (io.Writer, error) { return nil, boom }, 0); !errors.Is(err, boom) {
		t.Fatalf("open 오류: %v", err)
	}
}

// If-Range 는 offset>0 일 때만 보낸다(처음부터 받는 요청에는 의미가 없다).
func TestDownloadRangeIfRange(t *testing.T) {
	var gotRange, gotIf string
	cl := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotRange, gotIf = r.Header.Get("Range"), r.Header.Get("If-Range")
		w.Write([]byte("x"))
	})
	open := func(int, http.Header) (io.Writer, error) { return io.Discard, nil }
	cl.DownloadRange(context.Background(), "/f", "k", 0, `"abc"`, open, 10)
	if gotRange != "" || gotIf != "" {
		t.Errorf("offset 0: Range=%q If-Range=%q", gotRange, gotIf)
	}
	cl.DownloadRange(context.Background(), "/f", "k", 7, `"abc"`, open, 10)
	if gotRange != "bytes=7-" || gotIf != `"abc"` {
		t.Errorf("offset 7: Range=%q If-Range=%q", gotRange, gotIf)
	}
}

// Retry-After 는 최대 60초로 자른다(서버가 이상한 값을 줘도 호출이 오래 붙잡히지 않게).
func TestRetryAfterCappedAndFilledByDo(t *testing.T) {
	cl := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(429)
		w.Write([]byte(`{"error":"upload_busy","message":"x"}`))
	})
	var ae *APIError
	err := cl.Do(context.Background(), "POST", "/v1/uploads/U/complete", "k", map[string]any{}, nil)
	if !errors.As(err, &ae) || ae.RetryAfter != 60*time.Second {
		t.Fatalf("Do: %v %+v", err, ae)
	}
	err = cl.UploadWith(context.Background(), "PUT", "/x", "k", bytes.NewReader([]byte("a")), 1, nil, nil)
	if !errors.As(err, &ae) || ae.RetryAfter != 60*time.Second {
		t.Fatalf("UploadWith: %v %+v", err, ae)
	}
}
