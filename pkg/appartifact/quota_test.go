package appartifact

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestQuotaContentKeyChecksumBinding(t *testing.T) {
	sum := sha256.Sum256([]byte("data"))
	checksum := base64.StdEncoding.EncodeToString(sum[:])
	canonical := "release-artifacts/org_" + strings.Repeat("a", 64) + "/echo/" + strings.Repeat("b", 64) + "/chunks/0/0"
	want := strings.Replace(canonical, "/chunks/", "/upload-attempts/", 1) + fmt.Sprintf("/%x", sum)
	got, err := uploadContentKey(canonical, checksum)
	if err != nil || got != want {
		t.Fatalf("%s %v", got, err)
	}
	for _, bad := range []string{"", "abcd", strings.TrimRight(checksum, "="), checksum + "\n"} {
		if _, err := uploadContentKey(canonical, bad); err == nil {
			t.Fatalf("accepted checksum %q", bad)
		}
	}
}

// QuotaTestEndpoint exposes the existing versioned service fixture to the external
// PostgreSQL integration tests without introducing a production test hook.
func QuotaTestEndpoint(t *testing.T, wrap func(http.Handler) http.Handler) (string, func() int64) {
	t.Helper()
	fake := &versionedS3{objects: map[string][]objectVersion{}, keys: map[string]bool{}}
	var handler http.Handler = fake
	if wrap != nil {
		handler = wrap(handler)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL, func() int64 {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		var total int64
		for _, versions := range fake.objects {
			for _, v := range versions {
				total += int64(len(v.data))
			}
		}
		return total
	}
}

func QuotaTestImporter(data []byte) *PublicImporter {
	p, _ := NewPublicImporter([]string{"models.example"}, time.Minute)
	p.client.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)), Request: r}, nil
	})
	return p
}

func TestQuotaInventoryVisitsEveryVersionPage(t *testing.T) {
	org := "org_" + strings.Repeat("a", 64)
	key := "release-artifacts/" + org + "/echo/" + strings.Repeat("b", 64) + "/files/weights"
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("key-marker") == "" {
			_, _ = io.WriteString(w, `<ListVersionsResult><IsTruncated>true</IsTruncated><NextKeyMarker>`+key+`</NextKeyMarker><NextVersionIdMarker>v999</NextVersionIdMarker>`)
			for i := range 1000 {
				fmt.Fprintf(w, `<Version><Key>%s</Key><VersionId>v%d</VersionId><Size>1</Size></Version>`, key, i)
			}
		} else {
			if r.URL.Query().Get("version-id-marker") != "v999" {
				t.Error("missing version cursor")
			}
			fmt.Fprintf(w, `<ListVersionsResult><IsTruncated>false</IsTruncated><Version><Key>%s</Key><VersionId>v1000</VersionId><Size>1</Size></Version>`, key)
		}
		_, _ = io.WriteString(w, `</ListVersionsResult>`)
	}))
	defer server.Close()
	obj, _ := fakeObjectStore(t, server.URL, "source", "fixture")
	inventory, err := obj.InventoryPayloads(t.Context(), org)
	if err != nil || pages != 2 || inventory[key] != 1001 {
		t.Fatalf("inventory=%v pages=%d error=%v", inventory, pages, err)
	}
}
