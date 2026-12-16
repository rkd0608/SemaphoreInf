package appapi

import (
	"bytes"
	"context"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUploadOnlyRetentionRunsAndAdvancesPages(t *testing.T) {
	calls := make(chan string, 4)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("continuation-token")
		calls <- cursor
		if r.URL.Query().Get("max-keys") != "64" {
			t.Error("unbounded page")
		}
		w.Header().Set("Content-Type", "application/xml")
		if cursor == "" {
			io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next-page</NextContinuationToken><Contents><Key>release-artifacts/unowned-data</Key><Size>1</Size></Contents></ListBucketResult>`)
		} else {
			io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
		}
	}))
	defer endpoint.Close()
	client := s3.NewFromConfig(aws.Config{Region: "test", Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "dummy", SecretAccessKey: "dummy"}, nil
	})}, func(o *s3.Options) { o.BaseEndpoint = &endpoint.URL; o.UsePathStyle = true })
	objects, err := appartifact.NewObjectStore(client, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	api := &Server{objects: objects, log: slog.New(slog.NewTextHandler(&log, nil))}
	next, err := api.maintainArtifactImports(t.Context(), "")
	if err != nil || next != "next-page" {
		t.Fatal(next, err)
	}
	next, err = api.maintainArtifactImports(t.Context(), next)
	if err != nil || next != "" {
		t.Fatal(next, err)
	}
	if <-calls != "" || <-calls != "next-page" {
		t.Fatal("cursor lost")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { api.RunArtifactRetention(ctx); close(done) }()
	select {
	case <-calls:
	case <-time.After(2 * time.Second):
		t.Fatal("upload-only retention did not run")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("retention did not stop")
	}
	if !strings.Contains(log.String(), "backlog_pending=true") || !strings.Contains(log.String(), "scanned_keys=1") {
		t.Fatal("page metrics missing", log.String())
	}
}
