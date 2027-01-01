package yiban

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/signing/contract"
)

func TestProviderSignSubmitUnconfirmedOnTruncatedResponse(t *testing.T) {
	up := newUpstream(t)
	var posts atomic.Int32
	full := []byte(`{"code":0,"msg":"","data":true}`)
	signIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Length", strconv.Itoa(len(full)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(full[:len(full)/2])
	}))
	t.Cleanup(signIn.Close)

	endpoints := up.endpoints()
	endpoints.SignIn = signIn.URL + "/nightAttendance/student/index/signIn"
	p := NewProvider(New(Config{Endpoints: endpoints}))

	_, err := p.Sign(context.Background(), providerSignRequest("attempt-unconfirmed"))
	if err == nil {
		t.Fatal("Sign error = nil, want ambiguous transport failure")
	}
	if !errors.Is(err, contract.ErrSubmitUnconfirmed) {
		t.Fatalf("Sign error = %v, want ErrSubmitUnconfirmed", err)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Sign error = %v, want io.ErrUnexpectedEOF", err)
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("signIn POSTs = %d, want 1", got)
	}
}

func TestProviderSignPreWriteFailureUntagged(t *testing.T) {
	up := newUpstream(t)
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	endpoints := up.endpoints()
	endpoints.SignIn = closedURL + "/nightAttendance/student/index/signIn"
	p := NewProvider(New(Config{Endpoints: endpoints}))

	_, err := p.Sign(context.Background(), providerSignRequest("attempt-refused"))
	if err == nil {
		t.Fatal("Sign error = nil, want connection refused")
	}
	if errors.Is(err, contract.ErrSubmitUnconfirmed) {
		t.Fatalf("Sign error = %v, want pre-write failure untagged", err)
	}
}
