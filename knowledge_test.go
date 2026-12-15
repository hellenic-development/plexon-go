package plexon_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

const knowledgePath = "/auth/company/payg/knowledge"

// knowledgeGolden reads one of the server's pinned management bodies. They
// are plain JSON bodies, not JSON-RPC answers, so the golden helper of the
// hosted tools does not fit.
func knowledgeGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "knowledge_"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var kayakUpdated = time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)

// wantKayakStore is knowledge_store.json, member by member.
func wantKayakStore() plexon.KnowledgeStore {
	return plexon.KnowledgeStore{
		ID:          "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b",
		Slug:        "kayak-club-handbook",
		Name:        "Kayak Club Handbook",
		Description: "Safety rules, boat bookings and the season calendar.",
		Aliases:     []string{"handbook"},
		SourceKind:  plexon.KnowledgeSourceUpload,
		Version:     3,
		Status:      plexon.KnowledgeStoreReady,
		Documents:   2,
		SourceBytes: 18432,
		Passages:    41,
		UpdatedAt:   kayakUpdated,
	}
}

func wantPaddlingStore() plexon.KnowledgeStore {
	return plexon.KnowledgeStore{
		ID:          "7a2d3b9f-4c5e-4f60-9bac-1d2e3f4a5b6c",
		Slug:        "paddling-guides",
		Name:        "Paddling guides",
		Description: "",
		Aliases:     []string{"vs_kayak42"},
		SourceKind:  plexon.KnowledgeSourceOpenAI,
		Version:     4,
		Status:      plexon.KnowledgeStoreReady,
		Documents:   3,
		SourceBytes: 5120,
		Passages:    12,
		UpdatedAt:   kayakUpdated,
	}
}

// wantSafetyRules is knowledge_document.json, member by member.
func wantSafetyRules() plexon.KnowledgeDocument {
	return plexon.KnowledgeDocument{
		ID:          "9a8b7c6d-5e4f-4a3b-9c2d-1e0f2a3b4c5d",
		Name:        "Safety Rules.md",
		Path:        "safety",
		MediaType:   "text/markdown",
		SHA256:      "3b5d8a1f9c2e4b7d6a0f1e2d3c4b5a69788776655443322110ffeeddccbbaa99",
		SourceBytes: 12288,
		Passages:    27,
		Status:      plexon.KnowledgeDocumentReady,
		CreatedAt:   kayakUpdated,
	}
}

func noRequest(t *testing.T, fs *fakeserver.Server) {
	t.Helper()
	if rs := fs.Requests(); len(rs) != 0 {
		t.Errorf("a request was sent: %s %s", rs[0].Method, rs[0].Path)
	}
}

// --- errors ---------------------------------------------------------------

func TestKnowledgeErrorKeysMatchTheirValues(t *testing.T) {
	for _, tc := range []struct {
		status int
		key    plexon.ErrorKey
		want   *plexon.Error
	}{
		{404, plexon.KeyKnowledgeStoreNotFound, plexon.ErrKnowledgeStoreNotFound},
		{404, plexon.KeyKnowledgeDocumentNotFound, plexon.ErrKnowledgeDocumentNotFound},
		{409, plexon.KeyKnowledgeSlugTaken, plexon.ErrKnowledgeSlugTaken},
		{413, plexon.KeyKnowledgeFileTooLarge, plexon.ErrKnowledgeFileTooLarge},
		{413, plexon.KeyKnowledgeQuotaExceeded, plexon.ErrKnowledgeQuotaExceeded},
		{413, plexon.KeyKnowledgeStoreTooLarge, plexon.ErrKnowledgeStoreTooLarge},
		{415, plexon.KeyKnowledgeFormatUnsupported, plexon.ErrKnowledgeFormatUnsupported},
		{422, plexon.KeyKnowledgeFileUnreadable, plexon.ErrKnowledgeFileUnreadable},
		{422, plexon.KeyKnowledgeFileNotUTF8, plexon.ErrKnowledgeFileNotUTF8},
		{422, plexon.KeyKnowledgeFileScanned, plexon.ErrKnowledgeFileScanned},
		{408, plexon.KeyKnowledgeUploadTimeout, plexon.ErrKnowledgeUploadTimeout},
		{503, plexon.KeyKnowledgeBusy, plexon.ErrKnowledgeBusy},
		{503, plexon.KeyKnowledgeUnavailable, plexon.ErrKnowledgeUnavailable},
		{400, plexon.KeyOpenAIKeyRefused, plexon.ErrOpenAIKeyRefused},
		{404, plexon.KeyOpenAIVectorStoreNotFound, plexon.ErrOpenAIVectorStoreNotFound},
		{502, plexon.KeyOpenAIUnreachable, plexon.ErrOpenAIUnreachable},
		{400, plexon.KeyInvalidRequest, &plexon.Error{Key: plexon.KeyInvalidRequest}},
	} {
		t.Run(string(tc.key), func(t *testing.T) {
			if tc.want == nil || tc.want.Key != tc.key {
				t.Fatalf("the Err value of %s carries %v", tc.key, tc.want)
			}
			c, fs := newClient(t, companyKey)
			fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.Error(tc.status, string(tc.key), "A sentence."))
			_, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.md"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("errors.Is(%v, %s) is false", err, tc.key)
			}
			pe, ok := errors.AsType[*plexon.Error](err)
			if !ok || pe.Status != tc.status || pe.Key != tc.key || pe.Message != "A sentence." {
				t.Errorf("error = %#v", pe)
			}
		})
	}
}

func TestKnowledgeErrorKeysAreTheServerWords(t *testing.T) {
	got := []plexon.ErrorKey{
		plexon.KeyKnowledgeStoreNotFound, plexon.KeyKnowledgeDocumentNotFound, plexon.KeyKnowledgeSlugTaken,
		plexon.KeyKnowledgeFileTooLarge, plexon.KeyKnowledgeQuotaExceeded, plexon.KeyKnowledgeStoreTooLarge,
		plexon.KeyKnowledgeFormatUnsupported, plexon.KeyKnowledgeFileUnreadable, plexon.KeyKnowledgeFileNotUTF8,
		plexon.KeyKnowledgeFileScanned, plexon.KeyKnowledgeUploadTimeout, plexon.KeyKnowledgeBusy,
		plexon.KeyKnowledgeUnavailable, plexon.KeyOpenAIKeyRefused, plexon.KeyOpenAIVectorStoreNotFound,
		plexon.KeyOpenAIUnreachable, plexon.KeyInvalidRequest,
	}
	want := []plexon.ErrorKey{
		"knowledge_store_not_found", "knowledge_document_not_found", "knowledge_slug_taken",
		"knowledge_file_too_large", "knowledge_quota_exceeded", "knowledge_store_too_large",
		"knowledge_format_unsupported", "knowledge_file_unreadable", "knowledge_file_not_utf8",
		"knowledge_file_scanned", "knowledge_upload_timeout", "knowledge_busy",
		"knowledge_unavailable", "openai_key_refused", "openai_vector_store_not_found",
		"openai_unreachable", "invalid_request",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v", got)
	}
}

// The closed sets of a store and a document are typed, with the values the
// server writes (server/internal/knowledgestore/types.go).
func TestKnowledgeClosedSetsAreTheServerWords(t *testing.T) {
	var (
		_ plexon.KnowledgeSourceKind     = plexon.KnowledgeStore{}.SourceKind
		_ plexon.KnowledgeStoreStatus    = plexon.KnowledgeStore{}.Status
		_ plexon.KnowledgeDocumentStatus = plexon.KnowledgeDocument{}.Status
	)
	got := []string{
		string(plexon.KnowledgeSourceUpload), string(plexon.KnowledgeSourceOpenAI), string(plexon.KnowledgeSourceMarketplace),
		string(plexon.KnowledgeStoreReady), string(plexon.KnowledgeDocumentReady), string(plexon.KnowledgeDocumentFailed),
	}
	want := []string{"upload", "openai", "marketplace", "ready", "ready", "failed"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("values = %v", got)
	}
}

func TestKnowledgeRetryable(t *testing.T) {
	for key, want := range map[plexon.ErrorKey]bool{
		plexon.KeyKnowledgeBusy:           true,
		plexon.KeyKnowledgeUploadTimeout:  true,
		plexon.KeyOpenAIUnreachable:       true,
		plexon.KeyKnowledgeUnavailable:    false,
		plexon.KeyKnowledgeFileNotUTF8:    false,
		plexon.KeyKnowledgeQuotaExceeded:  false,
		plexon.KeyOpenAIKeyRefused:        false,
		plexon.KeyKnowledgeStoreNotFound:  false,
		plexon.KeyKnowledgeFileScanned:    false,
		plexon.KeyKnowledgeFileTooLarge:   false,
		plexon.KeyKnowledgeFileUnreadable: false,
	} {
		if got := (&plexon.Error{Status: 503, Key: key}).Retryable(); got != want {
			t.Errorf("Retryable(%s) = %v, want %v", key, got, want)
		}
	}
}

// limit_name is a word and limit a number: a body with the word alone must
// decode, and the number must stay zero.
func TestKnowledgeErrorLimitNameWithoutLimitDecodes(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.ErrorWith(413, "knowledge_file_too_large",
		"The file is larger than the 25 MB limit.", map[string]any{"limit_name": "bytes"}))
	_, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.md"})
	pe, ok := errors.AsType[*plexon.Error](err)
	if !ok {
		t.Fatalf("err = %v", err)
	}
	if pe.LimitName != "bytes" || pe.Limit != 0 || pe.DocumentID != "" || pe.Message != "The file is larger than the 25 MB limit." {
		t.Errorf("error = %#v", pe)
	}
}

// --- reads ----------------------------------------------------------------

func TestKnowledgeStoresDecodesTheGolden(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET "+knowledgePath+"/stores", fakeserver.JSON(200, knowledgeGolden(t, "stores_list")))
	k, err := c.KnowledgeStores(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := &plexon.Knowledge{
		Stores:    []plexon.KnowledgeStore{wantKayakStore(), wantPaddlingStore()},
		UsedBytes: 23552,
		CapBytes:  1073741824,
	}
	if !reflect.DeepEqual(k, want) {
		t.Errorf("got  %+v\nwant %+v", k, want)
	}
	r := fs.Last()
	if r.Method != http.MethodGet || r.Header.Get("X-Plexon-Handle") != "" || r.Header.Get("Authorization") != "Bearer "+companyKey {
		t.Errorf("request = %s %s %v", r.Method, r.Path, r.Header)
	}
}

func TestKnowledgeStoreDetailDecodesTheGolden(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET "+knowledgePath+"/stores/6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b", fakeserver.JSON(200, knowledgeGolden(t, "store_detail")))
	d, err := c.KnowledgeStore(context.Background(), "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b")
	if err != nil {
		t.Fatal(err)
	}
	scan := plexon.KnowledgeDocument{
		ID:          "0b1c2d3e-4f5a-4b6c-8d7e-9f0a1b2c3d4e",
		Name:        "Season Calendar.pdf",
		Path:        "",
		MediaType:   "application/pdf",
		SHA256:      "c0a1b2c3d4e5f60718293a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d",
		SourceBytes: 6144,
		Status:      plexon.KnowledgeDocumentFailed,
		Error:       "This PDF has no text to read. Its pages are images.",
		ErrorCode:   plexon.KeyKnowledgeFileScanned,
		CreatedAt:   kayakUpdated,
	}
	want := &plexon.KnowledgeStoreDetail{Store: wantKayakStore(), Documents: []plexon.KnowledgeDocument{scan, wantSafetyRules()}}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("got  %+v\nwant %+v", d, want)
	}
}

// A store, a list and an import that come without their lists still answer
// empty lists, never nil.
func TestKnowledgeListsAreNeverNil(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET "+knowledgePath+"/stores", fakeserver.JSON(200, `{"stores":null,"used_bytes":0,"cap_bytes":1}`),
		fakeserver.JSON(200, `{"stores":[{"id":"s1","aliases":null}],"used_bytes":0,"cap_bytes":1}`))
	fs.On("GET "+knowledgePath+"/stores/s1", fakeserver.JSON(200, `{"store":{"id":"s1"},"documents":null}`))
	fs.On("POST "+knowledgePath+"/stores", fakeserver.JSON(201, `{"id":"s1","name":"A"}`))
	fs.On("POST "+knowledgePath+"/stores/import/openai", fakeserver.JSON(200, `{"store":{"id":"s1"},"imported":0,"skipped":0,"failed":null,"removed_upstream":0,"done":true}`))

	k, err := c.KnowledgeStores(context.Background())
	if err != nil || k.Stores == nil {
		t.Errorf("empty list: %+v, %v", k, err)
	}
	k, err = c.KnowledgeStores(context.Background())
	if err != nil || len(k.Stores) != 1 || k.Stores[0].Aliases == nil {
		t.Errorf("a store with null aliases: %+v, %v", k, err)
	}
	d, err := c.KnowledgeStore(context.Background(), "s1")
	if err != nil || d.Documents == nil || d.Store.Aliases == nil {
		t.Errorf("detail: %+v, %v", d, err)
	}
	s, err := c.CreateKnowledgeStore(context.Background(), "A")
	if err != nil || s.Aliases == nil {
		t.Errorf("created: %+v, %v", s, err)
	}
	r, err := c.ImportOpenAIVectorStore(context.Background(), plexon.OpenAIImport{APIKey: "k", VectorStoreID: "vs_1"})
	if err != nil || r.Failed == nil || r.Store == nil || r.Store.Aliases == nil {
		t.Errorf("import: %+v, %v", r, err)
	}
}

// --- refusals before anything is sent -------------------------------------

func TestKnowledgeCallsRefuseAUserKey(t *testing.T) {
	c, fs := newClient(t, userKey)
	ctx := context.Background()
	up := plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.md"}
	errs := map[string]error{}
	_, errs["list"] = c.KnowledgeStores(ctx)
	_, errs["read"] = c.KnowledgeStore(ctx, "s1")
	_, errs["create"] = c.CreateKnowledgeStore(ctx, "A")
	_, errs["update"] = c.UpdateKnowledgeStore(ctx, "s1")
	_, errs["rename"] = c.RenameKnowledgeStore(ctx, "s1", "B")
	errs["delete"] = c.DeleteKnowledgeStore(ctx, "s1")
	_, errs["upload"] = c.UploadKnowledgeDocument(ctx, "s1", up)
	errs["delete document"] = c.DeleteKnowledgeDocument(ctx, "s1", "d1")
	_, errs["empty"] = c.EmptyKnowledgeStore(ctx, "s1")
	_, errs["download"] = c.DownloadKnowledgeStore(ctx, "s1", io.Discard)
	_, errs["import"] = c.ImportOpenAIVectorStore(ctx, plexon.OpenAIImport{APIKey: "k", VectorStoreID: "vs_1"})
	for name, err := range errs {
		if !errors.Is(err, plexon.ErrWrongKey) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	noRequest(t, fs)
}

func TestKnowledgeCallsRefuseAnEmptyID(t *testing.T) {
	c, fs := newClient(t, companyKey)
	ctx := context.Background()
	up := plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.md"}
	errs := map[string]error{}
	_, errs["read"] = c.KnowledgeStore(ctx, "")
	_, errs["update"] = c.UpdateKnowledgeStore(ctx, "", plexon.WithStoreName("B"))
	_, errs["rename"] = c.RenameKnowledgeStore(ctx, "", "B")
	errs["delete"] = c.DeleteKnowledgeStore(ctx, "")
	_, errs["upload"] = c.UploadKnowledgeDocument(ctx, "", up)
	errs["delete document, no store"] = c.DeleteKnowledgeDocument(ctx, "", "d1")
	errs["delete document, no document"] = c.DeleteKnowledgeDocument(ctx, "s1", "")
	_, errs["empty, no store"] = c.EmptyKnowledgeStore(ctx, "")
	_, errs["download, no store"] = c.DownloadKnowledgeStore(ctx, "", io.Discard)
	_, errs["download, no writer"] = c.DownloadKnowledgeStore(ctx, "s1", nil)
	_, errs["create, no name"] = c.CreateKnowledgeStore(ctx, "")
	_, errs["rename, no name"] = c.RenameKnowledgeStore(ctx, "s1", "")
	for name, err := range errs {
		if err == nil || errors.Is(err, plexon.ErrWrongKey) {
			t.Errorf("%s: err = %v", name, err)
		}
		if _, ok := errors.AsType[*plexon.Error](err); ok {
			t.Errorf("%s: a refusal before sending is not a server error: %v", name, err)
		}
	}
	noRequest(t, fs)
}

// An id goes into the path as one escaped segment.
func TestKnowledgeIDsArePathEscaped(t *testing.T) {
	c, fs := newClient(t, companyKey)
	var got []string
	record := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.Method+" "+r.URL.EscapedPath())
			fakeserver.JSON(status, body)(w, r)
		}
	}
	store := knowledgeGolden(t, "store")
	fs.On("GET "+knowledgePath+"/stores/a/b c", record(200, knowledgeGolden(t, "store_detail")))
	fs.On("PUT "+knowledgePath+"/stores/a/b c", record(200, store))
	fs.On("DELETE "+knowledgePath+"/stores/a/b c", record(204, ""))
	fs.On("POST "+knowledgePath+"/stores/a/b c/documents", record(201, knowledgeGolden(t, "document")))
	fs.On("DELETE "+knowledgePath+"/stores/a/b c/documents/d?1", record(204, ""))
	fs.On("POST "+knowledgePath+"/stores/a/b c/empty", record(200, `{"removed":0}`))
	ctx := context.Background()
	if _, err := c.KnowledgeStore(ctx, "a/b c"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RenameKnowledgeStore(ctx, "a/b c", "B"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteKnowledgeStore(ctx, "a/b c"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UploadKnowledgeDocument(ctx, "a/b c", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.md"}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteKnowledgeDocument(ctx, "a/b c", "d?1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EmptyKnowledgeStore(ctx, "a/b c"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET " + knowledgePath + "/stores/a%2Fb%20c",
		"PUT " + knowledgePath + "/stores/a%2Fb%20c",
		"DELETE " + knowledgePath + "/stores/a%2Fb%20c",
		"POST " + knowledgePath + "/stores/a%2Fb%20c/documents",
		"DELETE " + knowledgePath + "/stores/a%2Fb%20c/documents/d%3F1",
		"POST " + knowledgePath + "/stores/a%2Fb%20c/empty",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("paths:\n got %q\nwant %q", got, want)
	}
}

// --- create, update, rename, delete ----------------------------------------

func TestKnowledgeCreateSendsOnlyWhatWasNamed(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores", fakeserver.JSON(201, knowledgeGolden(t, "store")))
	ctx := context.Background()
	s, err := c.CreateKnowledgeStore(ctx, "Kayak Club Handbook")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*s, wantKayakStore()) {
		t.Errorf("store = %+v", s)
	}
	if got := string(fs.Last().Body); got != `{"name":"Kayak Club Handbook"}` {
		t.Errorf("name alone: body = %s", got)
	}
	if _, err := c.CreateKnowledgeStore(ctx, "Kayak Club Handbook", plexon.WithStoreSlug("kayak"),
		plexon.WithStoreDescription("Safety rules."), plexon.WithStoreAliases("handbook", "rules")); err != nil {
		t.Fatal(err)
	}
	if got := string(fs.Last().Body); got != `{"aliases":["handbook","rules"],"description":"Safety rules.","name":"Kayak Club Handbook","slug":"kayak"}` {
		t.Errorf("every member: body = %s", got)
	}
	if r := fs.Last(); r.Method != http.MethodPost || r.Path != knowledgePath+"/stores" {
		t.Errorf("request = %s %s", r.Method, r.Path)
	}
}

func TestKnowledgeUpdateSendsOnlyWhatWasNamed(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("PUT "+knowledgePath+"/stores/s1", fakeserver.JSON(200, knowledgeGolden(t, "store")))
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		changes []plexon.KnowledgeStoreChange
		want    string
	}{
		{"no change", nil, `{}`},
		{"name", []plexon.KnowledgeStoreChange{plexon.WithStoreName("Handbook")}, `{"name":"Handbook"}`},
		{"slug", []plexon.KnowledgeStoreChange{plexon.WithStoreSlug("hb")}, `{"slug":"hb"}`},
		{"empty description", []plexon.KnowledgeStoreChange{plexon.WithStoreDescription("")}, `{"description":""}`},
		{"aliases", []plexon.KnowledgeStoreChange{plexon.WithStoreAliases("a", "b")}, `{"aliases":["a","b"]}`},
		{"no aliases", []plexon.KnowledgeStoreChange{plexon.WithoutStoreAliases()}, `{"aliases":[]}`},
		{"aliases with no names", []plexon.KnowledgeStoreChange{plexon.WithStoreAliases()}, `{"aliases":[]}`},
		{"the later wins", []plexon.KnowledgeStoreChange{plexon.WithStoreAliases("a"), plexon.WithoutStoreAliases()}, `{"aliases":[]}`},
	} {
		s, err := c.UpdateKnowledgeStore(ctx, "s1", tc.changes...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(*s, wantKayakStore()) {
			t.Errorf("%s: store = %+v", tc.name, s)
		}
		if got := string(fs.Last().Body); got != tc.want {
			t.Errorf("%s: body = %s, want %s", tc.name, got, tc.want)
		}
	}
	// The aliases a caller passed are copied: a later change to the slice
	// does not reach a body.
	names := []string{"a"}
	change := plexon.WithStoreAliases(names...)
	names[0] = "z"
	if _, err := c.UpdateKnowledgeStore(ctx, "s1", change); err != nil {
		t.Fatal(err)
	}
	if got := string(fs.Last().Body); got != `{"aliases":["a"]}` {
		t.Errorf("copied aliases: body = %s", got)
	}
}

func TestKnowledgeRenameAndDeletes(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("PUT "+knowledgePath+"/stores/s1", fakeserver.JSON(200, knowledgeGolden(t, "store")))
	fs.On("DELETE "+knowledgePath+"/stores/s1", fakeserver.JSON(204, ""))
	fs.On("DELETE "+knowledgePath+"/stores/s1/documents/d1", fakeserver.JSON(204, ""))
	ctx := context.Background()
	if _, err := c.RenameKnowledgeStore(ctx, "s1", "Handbook"); err != nil {
		t.Fatal(err)
	}
	if got := string(fs.Last().Body); got != `{"name":"Handbook"}` {
		t.Errorf("rename: body = %s", got)
	}
	if err := c.DeleteKnowledgeStore(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if r := fs.Last(); r.Method != http.MethodDelete || len(r.Body) != 0 {
		t.Errorf("delete: %s %s %q", r.Method, r.Path, r.Body)
	}
	if err := c.DeleteKnowledgeDocument(ctx, "s1", "d1"); err != nil {
		t.Fatal(err)
	}
	if r := fs.Last(); r.Method != http.MethodDelete || r.Path != knowledgePath+"/stores/s1/documents/d1" {
		t.Errorf("delete document: %s %s", r.Method, r.Path)
	}
}

// Emptying a store is a POST to a path of its own, with no body, and answers
// the count of the documents that went.
func TestKnowledgeEmptyStore(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/empty", fakeserver.JSON(200, `{"removed":7}`))
	fs.On("POST "+knowledgePath+"/stores/s2/empty", fakeserver.JSON(200, `{"removed":0}`))
	fs.On("POST "+knowledgePath+"/stores/s3/empty", fakeserver.Error(404, "knowledge_store_not_found", "That knowledge store does not exist."))
	ctx := context.Background()
	removed, err := c.EmptyKnowledgeStore(ctx, "s1")
	if err != nil || removed != 7 {
		t.Fatalf("removed = %d, err = %v", removed, err)
	}
	if r := fs.Last(); r.Method != http.MethodPost || r.Path != knowledgePath+"/stores/s1/empty" || len(r.Body) != 0 {
		t.Errorf("empty: %s %s %q", r.Method, r.Path, r.Body)
	}
	if removed, err := c.EmptyKnowledgeStore(ctx, "s2"); err != nil || removed != 0 {
		t.Errorf("an empty store: removed = %d, err = %v", removed, err)
	}
	if removed, err := c.EmptyKnowledgeStore(ctx, "s3"); !errors.Is(err, plexon.ErrKnowledgeStoreNotFound) || removed != 0 {
		t.Errorf("another company's store: removed = %d, err = %v", removed, err)
	}
}

func TestKnowledgeNotFoundIsTyped(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("DELETE "+knowledgePath+"/stores/s1/documents/d1", fakeserver.Error(404, "knowledge_document_not_found", "That document does not exist in this store."))
	fs.On("GET "+knowledgePath+"/stores/s2", fakeserver.Error(404, "knowledge_store_not_found", "That knowledge store does not exist."))
	if err := c.DeleteKnowledgeDocument(context.Background(), "s1", "d1"); !errors.Is(err, plexon.ErrKnowledgeDocumentNotFound) {
		t.Errorf("err = %v", err)
	}
	if _, err := c.KnowledgeStore(context.Background(), "s2"); !errors.Is(err, plexon.ErrKnowledgeStoreNotFound) {
		t.Errorf("err = %v", err)
	}
}

// --- upload ---------------------------------------------------------------

// uploadPart is one part of a multipart body the fake received.
type uploadPart struct {
	header   map[string][]string
	filename string
	data     string
}

// uploadParts parses the multipart body of a recorded request.
func uploadParts(t *testing.T, r fakeserver.Request) map[string]uploadPart {
	t.Helper()
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		t.Fatalf("content type %q: %v", r.Header.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(bytes.NewReader(r.Body), params["boundary"])
	parts := map[string]uploadPart{}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return parts
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := parts[p.FormName()]; dup {
			t.Errorf("part %q sent twice", p.FormName())
		}
		parts[p.FormName()] = uploadPart{header: p.Header, filename: p.FileName(), data: string(b)}
	}
}

func TestKnowledgeUploadSendsTheParts(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.JSON(201, knowledgeGolden(t, "document")))
	ctx := context.Background()
	doc, err := c.UploadKnowledgeDocument(ctx, "s1", plexon.KnowledgeUpload{
		File: strings.NewReader("# Safety\nWear a vest."), Filename: "Safety Rules.md", Path: "safety", Encoding: "windows-1253",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*doc, wantSafetyRules()) {
		t.Errorf("document = %+v", doc)
	}
	parts := uploadParts(t, fs.Last())
	if len(parts) != 3 {
		t.Errorf("parts = %v", parts)
	}
	f := parts["file"]
	if f.filename != "Safety Rules.md" || f.data != "# Safety\nWear a vest." {
		t.Errorf("file part = %+v", f)
	}
	if got := f.header["Content-Type"]; len(got) != 1 || got[0] != "text/markdown" {
		t.Errorf("file part type = %q", got)
	}
	if got := parts["path"]; got.data != "safety" || got.filename != "" {
		t.Errorf("path part = %+v", got)
	}
	if got := parts["encoding"]; got.data != "windows-1253" || got.filename != "" {
		t.Errorf("encoding part = %+v", got)
	}

	// With no path and no encoding, only the file goes.
	if _, err := c.UploadKnowledgeDocument(ctx, "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.txt"}); err != nil {
		t.Fatal(err)
	}
	parts = uploadParts(t, fs.Last())
	if _, ok := parts["path"]; ok {
		t.Error("an empty path was sent")
	}
	if _, ok := parts["encoding"]; ok {
		t.Error("an empty encoding was sent")
	}
	if len(parts) != 1 {
		t.Errorf("parts = %v", parts)
	}
}

func TestKnowledgeUploadMediaTypeComesFromTheExtension(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.JSON(201, knowledgeGolden(t, "document")))
	for name, want := range map[string]string{
		"a.md":       "text/markdown",
		"a.markdown": "text/markdown",
		"a.txt":      "text/plain",
		"a.text":     "text/plain",
		"a.html":     "text/html",
		"a.htm":      "text/html",
		"a.csv":      "text/csv",
		"a.tsv":      "text/tab-separated-values",
		"a.json":     "application/json",
		"a.pdf":      "application/pdf",
		"a.docx":     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"a.xlsx":     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"A.PDF":      "application/pdf",
		"Notes.Md":   "text/markdown",
		"a.rtf":      "application/octet-stream",
		"noext":      "application/octet-stream",
		"a.tar.gz":   "application/octet-stream",
	} {
		if _, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: name, Encoding: "utf-8"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f := uploadParts(t, fs.Last())["file"]
		// One value, the bare type: never a charset, which travels in the
		// encoding field alone.
		if got := f.header["Content-Type"]; len(got) != 1 || got[0] != want {
			t.Errorf("%s: type = %q, want %q", name, got, want)
		}
		if f.filename != name {
			t.Errorf("%s: filename = %q", name, f.filename)
		}
	}
}

// A filename with a quote reaches the server whole, escaped as mime/multipart
// escapes it.
func TestKnowledgeUploadEscapesTheFilename(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.JSON(201, knowledgeGolden(t, "document")))
	name := `Club "rules" 2026.md`
	if _, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: name}); err != nil {
		t.Fatal(err)
	}
	f := uploadParts(t, fs.Last())["file"]
	if f.filename != name {
		t.Errorf("filename = %q", f.filename)
	}
	if got, want := f.header["Content-Disposition"], []string{multipart.FileContentDisposition("file", name)}; !reflect.DeepEqual(got, want) {
		t.Errorf("disposition = %q, want %q", got, want)
	}
}

func TestKnowledgeUploadRefusesBeforeSending(t *testing.T) {
	c, fs := newClient(t, companyKey)
	for name, up := range map[string]plexon.KnowledgeUpload{
		"no file":        {Filename: "a.md"},
		"no filename":    {File: strings.NewReader("x")},
		"a slash":        {File: strings.NewReader("x"), Filename: "safety/a.md"},
		"a backslash":    {File: strings.NewReader("x"), Filename: `safety\a.md`},
		"a leading path": {File: strings.NewReader("x"), Filename: "/a.md"},
	} {
		if _, err := c.UploadKnowledgeDocument(context.Background(), "s1", up); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	noRequest(t, fs)
}

func TestKnowledgeUploadUnchangedDecodes(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.JSON(200, knowledgeGolden(t, "document_unchanged")))
	doc, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "Safety Rules.md", Path: "safety"})
	if err != nil {
		t.Fatal(err)
	}
	want := wantSafetyRules()
	want.Unchanged = true
	if !reflect.DeepEqual(*doc, want) {
		t.Errorf("document = %+v", doc)
	}
}

// TestKnowledgeDocumentUnreadPages holds the three states of unread_pages: a
// count, a zero that is still a count, and no key at all, which is "never
// counted" and must not read as zero.
func TestKnowledgeDocumentUnreadPages(t *testing.T) {
	pdf := knowledgeGolden(t, "document_pdf_unread_pages")
	zero := strings.Replace(pdf, `"unread_pages": 2`, `"unread_pages": 0`, 1)
	if zero == pdf {
		t.Fatal("the golden no longer carries \"unread_pages\": 2")
	}
	for name, tc := range map[string]struct {
		body string
		want *int
	}{
		"two pages unread":  {pdf, new(2)},
		"every page read":   {zero, new(0)},
		"never counted":     {knowledgeGolden(t, "document"), nil},
		"unchanged, no key": {knowledgeGolden(t, "document_unchanged"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, fs := newClient(t, companyKey)
			fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.JSON(201, tc.body))
			doc, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "Fleet Manual.pdf"})
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.want == nil && doc.UnreadPages != nil:
				t.Errorf("UnreadPages = %d, want nil", *doc.UnreadPages)
			case tc.want != nil && doc.UnreadPages == nil:
				t.Errorf("UnreadPages = nil, want %d", *tc.want)
			case tc.want != nil && *doc.UnreadPages != *tc.want:
				t.Errorf("UnreadPages = %d, want %d", *doc.UnreadPages, *tc.want)
			}
		})
	}
	// Marshalled back, nil leaves the member out and a pointer to 0 keeps it.
	for _, tc := range []struct {
		pages      *int
		has, lacks string
	}{
		{nil, "", `"unread_pages"`},
		{new(0), `"unread_pages":0`, ""},
	} {
		out, err := json.Marshal(plexon.KnowledgeDocument{UnreadPages: tc.pages})
		if err != nil {
			t.Fatal(err)
		}
		if tc.has != "" && !strings.Contains(string(out), tc.has) {
			t.Errorf("marshal = %s, want %s", out, tc.has)
		}
		if tc.lacks != "" && strings.Contains(string(out), tc.lacks) {
			t.Errorf("marshal = %s, want no %s", out, tc.lacks)
		}
	}
}

func uploadAnswer(t *testing.T, h http.HandlerFunc) error {
	t.Helper()
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", h)
	_, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.pdf"})
	if err == nil {
		t.Fatal("no error")
	}
	return err
}

const goldenDocumentID = "0b1c2d3e-4f5a-4b6c-8d7e-9f0a1b2c3d4e"

func TestKnowledgeUploadNotUTF8IsTyped(t *testing.T) {
	err := uploadAnswer(t, fakeserver.JSON(422, knowledgeGolden(t, "error_file_not_utf8")))
	ne, ok := errors.AsType[*plexon.KnowledgeNotUTF8Error](err)
	if !ok {
		t.Fatalf("err = %T %v", err, err)
	}
	if ne.DocumentID != goldenDocumentID || ne.Err == nil || ne.Err.DocumentID != goldenDocumentID {
		t.Errorf("error = %#v", ne)
	}
	if !errors.Is(err, plexon.ErrKnowledgeFileNotUTF8) {
		t.Error("errors.Is is false")
	}
	pe, ok := errors.AsType[*plexon.Error](err)
	if !ok || pe.Status != 422 || pe.Message != "The file is not UTF-8 text. Upload it again with its encoding in the encoding field, for example windows-1253." {
		t.Errorf("*Error = %#v", pe)
	}
	if err.Error() != pe.Error() {
		t.Errorf("Error() = %q, want %q", err.Error(), pe.Error())
	}
	if _, ok := errors.AsType[*plexon.KnowledgeScannedError](err); ok {
		t.Error("not UTF-8 read as a scan")
	}
}

func TestKnowledgeUploadScannedIsTyped(t *testing.T) {
	err := uploadAnswer(t, fakeserver.JSON(422, knowledgeGolden(t, "error_file_scanned")))
	se, ok := errors.AsType[*plexon.KnowledgeScannedError](err)
	if !ok {
		t.Fatalf("err = %T %v", err, err)
	}
	if se.DocumentID != goldenDocumentID || se.Err == nil || se.Err.DocumentID != goldenDocumentID {
		t.Errorf("error = %#v", se)
	}
	if !errors.Is(err, plexon.ErrKnowledgeFileScanned) {
		t.Error("errors.Is is false")
	}
	pe, ok := errors.AsType[*plexon.Error](err)
	if !ok || pe.Status != 422 || pe.Message != "This PDF has no text to read. Its pages are images." {
		t.Errorf("*Error = %#v", pe)
	}
	if _, ok := errors.AsType[*plexon.KnowledgeNotUTF8Error](err); ok {
		t.Error("a scan read as not UTF-8")
	}
}

// The typed error follows the key, never the sentence.
func TestKnowledgeUploadTypedErrorsFollowTheKey(t *testing.T) {
	err := uploadAnswer(t, fakeserver.ErrorWith(422, "knowledge_file_scanned", "Some other sentence.", map[string]any{"document_id": "d9"}))
	if se, ok := errors.AsType[*plexon.KnowledgeScannedError](err); !ok || se.DocumentID != "d9" || se.Err.Message != "Some other sentence." {
		t.Errorf("scanned key, other sentence: %T %v", err, err)
	}
	err = uploadAnswer(t, fakeserver.ErrorWith(422, "knowledge_file_unreadable", "This PDF has no text to read. Its pages are images.", map[string]any{"document_id": "d9"}))
	if _, ok := errors.AsType[*plexon.KnowledgeScannedError](err); ok {
		t.Error("unreadable key with the scan's sentence read as a scan")
	}
	pe, ok := err.(*plexon.Error)
	if !ok || pe.Key != plexon.KeyKnowledgeFileUnreadable || pe.DocumentID != "d9" {
		t.Errorf("unreadable: %T %#v", err, err)
	}
	err = uploadAnswer(t, fakeserver.ErrorWith(422, "knowledge_file_unreadable", "The file is not UTF-8 text.", nil))
	if _, ok := errors.AsType[*plexon.KnowledgeNotUTF8Error](err); ok {
		t.Error("unreadable key with a UTF-8 sentence read as not UTF-8")
	}
}

func TestKnowledgeUploadWorkbookTooLargeIsPlain(t *testing.T) {
	err := uploadAnswer(t, fakeserver.JSON(413, knowledgeGolden(t, "error_file_too_large_workbook")))
	pe, ok := err.(*plexon.Error)
	if !ok {
		t.Fatalf("err = %T %v", err, err)
	}
	want := plexon.Error{
		Status:     413,
		Key:        plexon.KeyKnowledgeFileTooLarge,
		Message:    "The workbook is too large to open. Upload the sheet as csv.",
		DocumentID: goldenDocumentID,
		LimitName:  "archive_bytes",
	}
	if !reflect.DeepEqual(*pe, want) {
		t.Errorf("got  %#v\nwant %#v", *pe, want)
	}
	if !errors.Is(err, plexon.ErrKnowledgeFileTooLarge) {
		t.Error("errors.Is is false")
	}
}

// A full store answers 400 invalid_request with the server's own sentence
// (server/internal/knowledgestore/ingest.go, the document count check). It is
// a plain error, and sending the same file again does not help.
func TestKnowledgeUploadToAFullStoreIsInvalidRequest(t *testing.T) {
	err := uploadAnswer(t, fakeserver.Error(400, "invalid_request", "A store can have at most 10,000 documents."))
	pe, ok := err.(*plexon.Error)
	if !ok {
		t.Fatalf("err = %T %v", err, err)
	}
	want := plexon.Error{Status: 400, Key: plexon.KeyInvalidRequest, Message: "A store can have at most 10,000 documents."}
	if !reflect.DeepEqual(*pe, want) {
		t.Errorf("got  %#v\nwant %#v", *pe, want)
	}
	if !errors.Is(err, &plexon.Error{Key: "invalid_request"}) {
		t.Error("errors.Is is false")
	}
	if pe.Retryable() {
		t.Error("a full store reads as retryable")
	}
}

// --- import ---------------------------------------------------------------

// testOpenAIKey is an invented value; no real key is used anywhere.
const testOpenAIKey = "sk-test-invented-0000000000000000"

func TestOpenAIImportSendsTheBodyAndDecodesTheGolden(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/import/openai", fakeserver.JSON(200, knowledgeGolden(t, "import_result")))
	ctx := context.Background()
	r, err := c.ImportOpenAIVectorStore(ctx, plexon.OpenAIImport{APIKey: testOpenAIKey, VectorStoreID: "vs_kayak42"})
	if err != nil {
		t.Fatal(err)
	}
	store := wantPaddlingStore()
	want := &plexon.OpenAIImportResult{
		Store:           &store,
		Imported:        3,
		Skipped:         1,
		Failed:          []plexon.OpenAIImportFailure{{Name: "Paddle Sizes.docx", Error: "OpenAI is still processing this file. Import again when it is done."}},
		RemovedUpstream: 1,
		Done:            true,
	}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("got  %+v\nwant %+v", r, want)
	}
	if got := string(fs.Last().Body); got != `{"api_key":"`+testOpenAIKey+`","vector_store_id":"vs_kayak42"}` {
		t.Errorf("least body = %s", got)
	}

	for _, tc := range []struct {
		in   plexon.OpenAIImport
		want map[string]any
	}{
		{plexon.OpenAIImport{APIKey: testOpenAIKey, VectorStoreID: "vs_1", Store: "handbook", Prune: true},
			map[string]any{"api_key": testOpenAIKey, "vector_store_id": "vs_1", "store": "handbook", "prune": true}},
		{plexon.OpenAIImport{APIKey: testOpenAIKey, VectorStoreID: "vs_1", Name: "Guides"},
			map[string]any{"api_key": testOpenAIKey, "vector_store_id": "vs_1", "name": "Guides"}},
	} {
		if _, err := c.ImportOpenAIVectorStore(ctx, tc.in); err != nil {
			t.Fatal(err)
		}
		if got := fs.Last().JSON(t); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("body = %v, want %v", got, tc.want)
		}
	}
}

func TestOpenAIImportCutShortHasNoStore(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/import/openai", fakeserver.JSON(200, `{"imported":0,"skipped":0,"failed":[],"removed_upstream":0,"done":false}`))
	r, err := c.ImportOpenAIVectorStore(context.Background(), plexon.OpenAIImport{APIKey: testOpenAIKey, VectorStoreID: "vs_1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Store != nil || r.Done || r.Failed == nil {
		t.Errorf("result = %+v", r)
	}
}

func TestOpenAIImportRefusesBeforeSending(t *testing.T) {
	c, fs := newClient(t, companyKey)
	for name, in := range map[string]plexon.OpenAIImport{
		"no key":             {VectorStoreID: "vs_1"},
		"a blank key":        {APIKey: "  ", VectorStoreID: "vs_1"},
		"no vector store":    {APIKey: testOpenAIKey},
		"store and name":     {APIKey: testOpenAIKey, VectorStoreID: "vs_1", Store: "handbook", Name: "Guides"},
		"a blank vector one": {APIKey: testOpenAIKey, VectorStoreID: " "},
	} {
		_, err := c.ImportOpenAIVectorStore(context.Background(), in)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if strings.Contains(err.Error(), testOpenAIKey) {
			t.Errorf("%s: the key is in the error: %v", name, err)
		}
	}
	noRequest(t, fs)
}

// The OpenAI key never appears in an error the library returns.
func TestOpenAIImportErrorsNeverCarryTheKey(t *testing.T) {
	for _, tc := range []struct {
		status int
		key    plexon.ErrorKey
		want   *plexon.Error
	}{
		{400, plexon.KeyOpenAIKeyRefused, plexon.ErrOpenAIKeyRefused},
		{404, plexon.KeyOpenAIVectorStoreNotFound, plexon.ErrOpenAIVectorStoreNotFound},
		{502, plexon.KeyOpenAIUnreachable, plexon.ErrOpenAIUnreachable},
	} {
		c, fs := newClient(t, companyKey)
		fs.On("POST "+knowledgePath+"/stores/import/openai", fakeserver.Error(tc.status, string(tc.key), "OpenAI refused the API key."))
		_, err := c.ImportOpenAIVectorStore(context.Background(), plexon.OpenAIImport{APIKey: testOpenAIKey, VectorStoreID: "vs_1"})
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v", tc.key, err)
		}
		if err != nil && strings.Contains(err.Error(), testOpenAIKey) {
			t.Errorf("%s: the key is in the error: %v", tc.key, err)
		}
	}
	// A transport failure names the route, never the body.
	c := plexon.New(companyKey, plexon.WithBaseURL("http://127.0.0.1:1"))
	_, err := c.ImportOpenAIVectorStore(context.Background(), plexon.OpenAIImport{APIKey: testOpenAIKey, VectorStoreID: "vs_1"})
	if err == nil || strings.Contains(err.Error(), testOpenAIKey) {
		t.Errorf("transport error = %v", err)
	}
}

// The key and the vector store's id go out trimmed of white space.
func TestOpenAIImportTrimsTheKeyAndTheVectorStoreID(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/import/openai", fakeserver.JSON(200, knowledgeGolden(t, "import_result")))
	if _, err := c.ImportOpenAIVectorStore(context.Background(), plexon.OpenAIImport{APIKey: " \t" + testOpenAIKey + "\n", VectorStoreID: "  vs_kayak42 "}); err != nil {
		t.Fatal(err)
	}
	if got := string(fs.Last().Body); got != `{"api_key":"`+testOpenAIKey+`","vector_store_id":"vs_kayak42"}` {
		t.Errorf("body = %s", got)
	}
}

// An OpenAIImport printed, logged or marshalled never shows its key, and
// still shows the rest.
func TestOpenAIImportNeverPrintsTheKey(t *testing.T) {
	in := plexon.OpenAIImport{APIKey: testOpenAIKey, VectorStoreID: "vs_kayak42", Store: "handbook", Prune: true}
	var jsonLog, textLog bytes.Buffer
	slog.New(slog.NewJSONHandler(&jsonLog, nil)).Info("import", "in", in)
	slog.New(slog.NewTextHandler(&textLog, nil)).Info("import", "in", &in)
	marshalled, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for what, s := range map[string]string{
		"%v":         fmt.Sprintf("%v", in),
		"%+v":        fmt.Sprintf("%+v", in),
		"%#v":        fmt.Sprintf("%#v", in),
		"%s":         fmt.Sprintf("%s", in), //lint:ignore S1025 the verb is what is tested
		"%v pointer": fmt.Sprintf("%v", &in),
		"%+v nested": fmt.Sprintf("%+v", struct{ In plexon.OpenAIImport }{in}),
		"slog json":  jsonLog.String(),
		"slog text":  textLog.String(),
		"json":       string(marshalled),
	} {
		if strings.Contains(s, testOpenAIKey) || strings.Contains(s, "invented") {
			t.Errorf("%s holds the key: %s", what, s)
		}
		if what != "json" && !strings.Contains(s, "vs_kayak42") {
			t.Errorf("%s lost the vector store's id: %s", what, s)
		}
		if what != "json" && !strings.Contains(s, "(hidden)") {
			t.Errorf("%s does not say the key is hidden: %s", what, s)
		}
	}
	// With no key set, nothing says one is hidden.
	if s := fmt.Sprintf("%v", plexon.OpenAIImport{VectorStoreID: "vs_1"}); strings.Contains(s, "(hidden)") {
		t.Errorf("no key: %s", s)
	}
}

// --- upload limits, names and media types -----------------------------------

// zeros reads zero bytes forever: a cheap large file.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestKnowledgeUploadRefusesAFileOverTheCapBeforeSending(t *testing.T) {
	c, fs := newClient(t, companyKey)
	_, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{
		File: io.LimitReader(zeros{}, plexon.MaxKnowledgeFileBytes+1), Filename: "big.csv",
	})
	if err == nil || !strings.Contains(err.Error(), "52428800") {
		t.Fatalf("err = %v, want a refusal that names %d bytes", err, plexon.MaxKnowledgeFileBytes)
	}
	if _, ok := errors.AsType[*plexon.Error](err); ok {
		t.Errorf("a refusal before sending is not a server error: %v", err)
	}
	noRequest(t, fs)
}

func TestKnowledgeUploadSendsAFileAtTheCap(t *testing.T) {
	var got int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			n, _ := io.Copy(io.Discard, p)
			if p.FormName() == "file" {
				got = n
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, knowledgeGolden(t, "document"))
	}))
	defer srv.Close()
	c := plexon.New(companyKey, plexon.WithBaseURL(srv.URL))
	if _, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{
		File: io.LimitReader(zeros{}, plexon.MaxKnowledgeFileBytes), Filename: "big.csv",
	}); err != nil {
		t.Fatal(err)
	}
	if got != plexon.MaxKnowledgeFileBytes {
		t.Errorf("the server read %d bytes of the file, want %d", got, plexon.MaxKnowledgeFileBytes)
	}
}

func TestKnowledgeUploadRefusesAControlCharacterInTheFilename(t *testing.T) {
	c, fs := newClient(t, companyKey)
	for _, name := range []string{"a\r.md", "a\n.md", "a\r\nX-Evil: 1.md", "a\x00.md", "a\t.md", "a\x1f.md", "a\x7f.md", "a\u0085.md"} {
		_, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: name})
		if err == nil || !strings.Contains(err.Error(), "control character") {
			t.Errorf("%q: err = %v", name, err)
		}
	}
	noRequest(t, fs)
}

func TestKnowledgeUploadMediaTypeAsGiven(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.JSON(201, knowledgeGolden(t, "document")))
	for _, tc := range []struct{ name, given, want string }{
		{"README", "text/plain", "text/plain"},
		{"notes.log", "text/plain", "text/plain"},
		{"a.md", "text/plain", "text/plain"},
		{"report", "application/pdf", "application/pdf"},
		{"README", "", "application/octet-stream"},
		{"a.md", "", "text/markdown"},
	} {
		up := plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: tc.name, MediaType: tc.given}
		if _, err := c.UploadKnowledgeDocument(context.Background(), "s1", up); err != nil {
			t.Fatalf("%s %q: %v", tc.name, tc.given, err)
		}
		if got := uploadParts(t, fs.Last())["file"].header["Content-Type"]; len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s %q: type = %q, want %q", tc.name, tc.given, got, tc.want)
		}
	}
}

// A name and a folder outside ASCII reach the server whole.
func TestKnowledgeUploadNonASCIINameAndPath(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST "+knowledgePath+"/stores/s1/documents", fakeserver.JSON(201, knowledgeGolden(t, "document")))
	const name, folder = "Τιμοκατάλογος 2026.md", "κανόνες/ασφάλεια"
	if _, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: name, Path: folder}); err != nil {
		t.Fatal(err)
	}
	parts := uploadParts(t, fs.Last())
	if got := parts["file"].filename; got != name {
		t.Errorf("filename = %q, want %q", got, name)
	}
	if got := parts["path"].data; got != folder {
		t.Errorf("path = %q, want %q", got, folder)
	}
}

// A transport failure of an upload comes back as it is: not an *Error, and
// none of the typed refusals.
func TestKnowledgeUploadTransportFailure(t *testing.T) {
	c := plexon.New(companyKey, plexon.WithBaseURL("http://127.0.0.1:1"))
	_, err := c.UploadKnowledgeDocument(context.Background(), "s1", plexon.KnowledgeUpload{File: strings.NewReader("x"), Filename: "a.md"})
	if err == nil {
		t.Fatal("no error")
	}
	if _, ok := errors.AsType[*plexon.Error](err); ok {
		t.Errorf("a transport failure read as a server error: %v", err)
	}
	if _, ok := errors.AsType[*plexon.KnowledgeNotUTF8Error](err); ok {
		t.Errorf("a transport failure read as not UTF-8: %v", err)
	}
	if _, ok := errors.AsType[*plexon.KnowledgeScannedError](err); ok {
		t.Errorf("a transport failure read as a scan: %v", err)
	}
}

// A rename with no name is refused before sending: on a user key for the
// key, on a company key for the name.
func TestKnowledgeRenameWithAnEmptyName(t *testing.T) {
	c, fs := newClient(t, userKey)
	if _, err := c.RenameKnowledgeStore(context.Background(), "s1", ""); !errors.Is(err, plexon.ErrWrongKey) {
		t.Errorf("user key: err = %v", err)
	}
	noRequest(t, fs)
	c, fs = newClient(t, companyKey)
	_, err := c.RenameKnowledgeStore(context.Background(), "s1", "")
	if err == nil || errors.Is(err, plexon.ErrWrongKey) || !strings.Contains(err.Error(), "name") {
		t.Errorf("company key: err = %v", err)
	}
	noRequest(t, fs)
}

// A typed refusal built by hand, with no *Error in it, neither panics nor
// unwraps to a typed nil.
func TestKnowledgeTypedErrorsZeroValue(t *testing.T) {
	for _, err := range []interface {
		error
		Unwrap() error
	}{&plexon.KnowledgeNotUTF8Error{}, &plexon.KnowledgeScannedError{}} {
		if s := err.Error(); s == "" {
			t.Errorf("%T: empty Error()", err)
		}
		if u := err.Unwrap(); u != nil {
			t.Errorf("%T: Unwrap() = %#v, want nil", err, u)
		}
		if errors.Is(err, plexon.ErrKnowledgeFileNotUTF8) || errors.Is(err, plexon.ErrKnowledgeFileScanned) {
			t.Errorf("%T: a zero value matches a key", err)
		}
	}
}

// --- download ---------------------------------------------------------------

const downloadRoute = "GET " + knowledgePath + "/stores/s1/documents.zip"

// kayakArchive is a zip as the server writes a store: an upload in its
// folder, and an imported PDF as its text under the name with ".txt" added.
func kayakArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct{ name, body string }{
		{"club/handbook.md", "# Handbook\n\nWear a buoyancy vest on the water."},
		{"price-list.pdf.txt", "Kayak hire: 15 an hour."},
	} {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The archive comes with no length, a piece at a time, and reaches the
// writer as it was sent.
func TestKnowledgeDownloadWritesTheArchive(t *testing.T) {
	c, fs := newClient(t, companyKey)
	archive := kayakArchive(t)
	fs.On(downloadRoute, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="kayak-club-handbook.zip"`)
		half := len(archive) / 2
		_, _ = w.Write(archive[:half])
		w.(http.Flusher).Flush()
		_, _ = w.Write(archive[half:])
	})
	var buf bytes.Buffer
	n, err := c.DownloadKnowledgeStore(context.Background(), "s1", &buf)
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(archive)) || !bytes.Equal(buf.Bytes(), archive) {
		t.Fatalf("%d bytes written, %d in the writer, %d sent", n, buf.Len(), len(archive))
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), n)
	if err != nil || len(zr.File) != 2 || zr.File[1].Name != "price-list.pdf.txt" {
		t.Fatalf("what was written does not open as the archive: %v", err)
	}
	r := fs.Last()
	if r.Method != http.MethodGet || r.Path != knowledgePath+"/stores/s1/documents.zip" || len(r.Body) != 0 {
		t.Errorf("request: %s %s %q", r.Method, r.Path, r.Body)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+companyKey {
		t.Errorf("Authorization %q", got)
	}
	if got := r.Header.Get("X-Plexon-Handle"); got != "" {
		t.Errorf("a company route was sent a handle: %q", got)
	}
	// A refusal comes as JSON, so the request takes both.
	if got := r.Header.Get("Accept"); got != "application/zip, application/json" {
		t.Errorf("Accept %q", got)
	}
}

func TestKnowledgeDownloadEscapesTheID(t *testing.T) {
	c, fs := newClient(t, companyKey)
	var got string
	archive := kayakArchive(t)
	fs.On("GET "+knowledgePath+"/stores/a/b c/documents.zip", func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.EscapedPath()
		_, _ = w.Write(archive)
	})
	if _, err := c.DownloadKnowledgeStore(context.Background(), "a/b c", io.Discard); err != nil {
		t.Fatal(err)
	}
	if want := knowledgePath + "/stores/a%2Fb%20c/documents.zip"; got != want {
		t.Errorf("path %q, want %q", got, want)
	}
}

// Every refusal comes before the first byte, so nothing reaches the writer.
func TestKnowledgeDownloadRefusalIsTypedAndWritesNothing(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On(downloadRoute,
		fakeserver.Error(503, "knowledge_busy", "The server is reading other documents. Try again in a minute."),
		fakeserver.Error(404, "knowledge_store_not_found", "That knowledge store does not exist."))
	for _, want := range []*plexon.Error{plexon.ErrKnowledgeBusy, plexon.ErrKnowledgeStoreNotFound} {
		var buf bytes.Buffer
		n, err := c.DownloadKnowledgeStore(context.Background(), "s1", &buf)
		if !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
		if n != 0 || buf.Len() != 0 {
			t.Errorf("%v: %d bytes written, %d in the writer", want, n, buf.Len())
		}
	}
}

// A busy server is worth another try, and the error that came back says so.
func TestKnowledgeDownloadBusyIsRetryable(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On(downloadRoute, fakeserver.Error(503, "knowledge_busy", "The server is reading other documents. Try again in a minute."))
	_, err := c.DownloadKnowledgeStore(context.Background(), "s1", io.Discard)
	if e, ok := errors.AsType[*plexon.Error](err); !ok || !e.Retryable() {
		t.Errorf("err = %v, want a refusal that is worth another try", err)
	}
}

// The server ends a download it cannot finish by cutting the connection. The
// call must fail: what reached the writer is not a whole archive.
func TestKnowledgeDownloadCutShortIsAnError(t *testing.T) {
	c, fs := newClient(t, companyKey)
	archive := kayakArchive(t)
	const sent = 40
	fs.On(downloadRoute, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(archive[:sent])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	var buf bytes.Buffer
	n, err := c.DownloadKnowledgeStore(context.Background(), "s1", &buf)
	if err == nil {
		t.Fatalf("a cut archive read as a whole download: %d bytes", n)
	}
	if _, ok := errors.AsType[*plexon.Error](err); ok {
		t.Errorf("a cut connection read as a refusal of the server: %v", err)
	}
	if n != int64(buf.Len()) || n > sent {
		t.Errorf("%d bytes reported, %d in the writer, %d sent", n, buf.Len(), sent)
	}
	if _, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len())); err == nil {
		t.Error("what was written opens as a whole archive")
	}
}

// storedZip is an archive that stopped right after a Word file. A Word file
// is a zip, and stored as it is its own end record is the last thing sent.
func storedZip(t *testing.T, inner []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "report.docx", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(inner); err != nil {
		t.Fatal(err)
	}
	if err := zw.Flush(); err != nil {
		t.Fatal(err)
	}
	return bytes.Clone(buf.Bytes())
}

// zip64End is the end of an archive too large for the end record's 32-bit
// fields: 100 bytes of entries, the 64-bit end record, the locator that
// names where it starts, and the end record with every field full.
func zip64End(locatorNames uint64) []byte {
	b := make([]byte, 100+56+20+22)
	binary.LittleEndian.PutUint32(b[100:], 0x06064b50)
	binary.LittleEndian.PutUint32(b[156:], 0x07064b50)
	binary.LittleEndian.PutUint64(b[164:], locatorNames)
	binary.LittleEndian.PutUint32(b[176:], 0x06054b50)
	binary.LittleEndian.PutUint16(b[186:], 0xFFFF)
	binary.LittleEndian.PutUint32(b[188:], 0xFFFFFFFF)
	binary.LittleEndian.PutUint32(b[192:], 0xFFFFFFFF)
	return b
}

// downloadOf answers one download with body, ended cleanly, and returns what
// the call wrote and said.
func downloadOf(t *testing.T, body []byte) ([]byte, int64, error) {
	t.Helper()
	c, fs := newClient(t, companyKey)
	fs.On(downloadRoute, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		// In pieces, so the archive's end is found across several reads.
		for len(body) > 0 {
			n := min(len(body), 50_000)
			_, _ = w.Write(body[:n])
			w.(http.Flusher).Flush()
			body = body[n:]
		}
	})
	var buf bytes.Buffer
	n, err := c.DownloadKnowledgeStore(context.Background(), "s1", &buf)
	return buf.Bytes(), n, err
}

// A body can end quietly and still be short: something between the server and
// the client may turn the server's cut into a clean end. A zip says for
// itself whether it is whole, so a nil error means a whole archive.
func TestKnowledgeDownloadQuietlyShortIsAnError(t *testing.T) {
	archive := kayakArchive(t)
	noLocator := zip64End(100)
	clear(noLocator[156:160])
	for name, body := range map[string][]byte{
		"cut inside an entry":    archive[:40],
		"cut by one byte":        archive[:len(archive)-1],
		"cut after a stored zip": storedZip(t, archive),
		"nothing at all":         nil,
		"64-bit, a locator with no record where it points": zip64End(40),
		"64-bit fields and no locator":                     noLocator,
		"bytes after the end record":                       append(bytes.Clone(archive), make([]byte, 40)...),
		// A file inside the archive that is a 64-bit zip itself counts from its
		// own first byte, so its locator names a place before the kept tail.
		"64-bit, a locator that points before what was kept": append(make([]byte, 70_000), zip64End(100)...),
	} {
		got, n, err := downloadOf(t, body)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: err = %v, want an unexpected end", name, err)
		}
		if _, ok := errors.AsType[*plexon.Error](err); ok {
			t.Errorf("%s: read as a refusal of the server: %v", name, err)
		}
		// The writer still has every byte that came: the caller decides what to do with the file.
		if n != int64(len(body)) || !bytes.Equal(got, body) {
			t.Errorf("%s: %d bytes reported, %d in the writer, %d sent", name, n, len(got), len(body))
		}
	}
}

// Every shape a whole archive ends in is taken: an empty store's, one with a
// comment, one larger than the tail the check keeps, and a 64-bit one.
func TestKnowledgeDownloadTakesEveryWholeArchive(t *testing.T) {
	build := func(fill func(zw *zip.Writer)) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		fill(zw)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	large := make([]byte, 300_000)
	for i := range large {
		large[i] = byte(i*31 + i>>8)
	}
	for name, body := range map[string][]byte{
		"an empty store": build(func(*zip.Writer) {}),
		"a comment":      build(func(zw *zip.Writer) { _ = zw.SetComment("kayak club") }),
		"a stored zip inside, and the archive's own end after it": build(func(zw *zip.Writer) {
			w, _ := zw.CreateHeader(&zip.FileHeader{Name: "report.docx", Method: zip.Store})
			_, _ = w.Write(kayakArchive(t))
		}),
		"larger than the kept tail": build(func(zw *zip.Writer) {
			w, _ := zw.CreateHeader(&zip.FileHeader{Name: "scan.pdf", Method: zip.Store})
			_, _ = w.Write(large)
		}),
		"64-bit":                            zip64End(100),
		"64-bit, larger than the kept tail": append(make([]byte, 70_000), zip64End(70_100)...),
	} {
		got, n, err := downloadOf(t, body)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if n != int64(len(body)) || !bytes.Equal(got, body) {
			t.Errorf("%s: %d bytes reported, %d in the writer, %d sent", name, n, len(got), len(body))
		}
	}
}

// fullDisk refuses every write.
type fullDisk struct{ err error }

func (f fullDisk) Write([]byte) (int, error) { return 0, f.err }

func TestKnowledgeDownloadWriterFailure(t *testing.T) {
	c, fs := newClient(t, companyKey)
	archive := kayakArchive(t)
	fs.On(downloadRoute, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) })
	full := errors.New("no space left on device")
	n, err := c.DownloadKnowledgeStore(context.Background(), "s1", fullDisk{full})
	if !errors.Is(err, full) || n != 0 {
		t.Errorf("n = %d, err = %v; want the writer's own error", n, err)
	}
}
