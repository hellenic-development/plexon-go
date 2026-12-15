package plexon

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"
)

const knowledgePath = paygPath + "/knowledge/stores"

// KnowledgeSourceKind says where a store's documents came from.
type KnowledgeSourceKind string

// The kinds of source a store has, as [KnowledgeStore.SourceKind] answers
// them.
const (
	KnowledgeSourceUpload KnowledgeSourceKind = "upload"
	KnowledgeSourceOpenAI KnowledgeSourceKind = "openai"
	// KnowledgeSourceMarketplace is reserved. No store has this kind today.
	KnowledgeSourceMarketplace KnowledgeSourceKind = "marketplace"
)

// KnowledgeStoreStatus is a store's state.
type KnowledgeStoreStatus string

// KnowledgeStoreReady is the one state a store has today.
const KnowledgeStoreReady KnowledgeStoreStatus = "ready"

// KnowledgeDocumentStatus says whether a document was read.
type KnowledgeDocumentStatus string

// The states of a document, as [KnowledgeDocument.Status] answers them.
const (
	KnowledgeDocumentReady  KnowledgeDocumentStatus = "ready"
	KnowledgeDocumentFailed KnowledgeDocumentStatus = "failed"
)

// KnowledgeStore is one knowledge store of your company. Knowledge stores
// hold your company's own documents on the Plexon server, read into passages
// that the hosted knowledge tools search and read. The calls of [Client] that
// manage them take your company key: list, create, change and delete stores,
// upload and delete documents, and import an OpenAI vector store. They are
// free. A user key is refused before anything is sent.
//
// The server's limits: one file up to 25 MB; 1,000 stores a company, 64
// aliases a store and 10,000 documents a store; and 1 GB of source documents
// for the whole company, the one limit Plexon can change for your company
// ([Knowledge.CapBytes] says yours). A store is named in these calls by its
// id alone: a slug or an alias answers [ErrKnowledgeStoreNotFound], and so
// does another company's store.
type KnowledgeStore struct {
	// ID names the store in every call here.
	ID string `json:"id"`
	// Slug and Aliases are other names the hosted tools and an import
	// accept. Aliases is sorted, and empty rather than nil.
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Aliases     []string `json:"aliases"`
	// SourceKind is where the store's documents came from.
	SourceKind KnowledgeSourceKind `json:"source_kind"`
	// Version goes up whenever the store's documents or slug change.
	Version int64 `json:"version"`
	// Status is [KnowledgeStoreReady].
	Status KnowledgeStoreStatus `json:"status"`
	// Documents counts every document, failed ones included.
	Documents int `json:"documents"`
	// SourceBytes is what the store's documents weigh against your
	// company's storage.
	SourceBytes int64     `json:"source_bytes"`
	Passages    int       `json:"passages"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Knowledge is every store of your company, by name, with what the company
// stores and its storage limit, both in bytes.
type Knowledge struct {
	// Stores is empty rather than nil.
	Stores    []KnowledgeStore `json:"stores"`
	UsedBytes int64            `json:"used_bytes"`
	CapBytes  int64            `json:"cap_bytes"`
}

// KnowledgeDocument is one document of a store.
type KnowledgeDocument struct {
	ID string `json:"id"`
	// Name is the file's name and Path the folder inside the store, empty
	// at the top. A path and a name together name one document.
	Name        string `json:"name"`
	Path        string `json:"path"`
	MediaType   string `json:"media_type"`
	SHA256      string `json:"sha256"`
	SourceBytes int64  `json:"source_bytes"`
	Passages    int    `json:"passages"`
	// UnreadPages is how many pages of a PDF the server could not read. Those
	// pages are stored with no text, so a search never finds what they hold.
	// It points to 0 when every page was read. It is nil when the document was
	// never counted: a file that is not a PDF, a failed document, one that came
	// through the OpenAI import, or a PDF stored by an older server. Nil is not
	// zero. To get a count for a PDF stored earlier, delete it and upload it
	// again: the same bytes uploaded over it answer Unchanged and gain none.
	UnreadPages *int `json:"unread_pages,omitempty"`
	// Status is [KnowledgeDocumentReady] or [KnowledgeDocumentFailed]. A
	// failed document counts against your company's storage like a ready one
	// until it is replaced or deleted.
	Status KnowledgeDocumentStatus `json:"status"`
	// Error and ErrorCode are, for a failed document, the sentence and the
	// key its upload answered, and empty otherwise. Branch on ErrorCode and
	// show Error.
	Error     string    `json:"error"`
	ErrorCode ErrorKey  `json:"error_code"`
	CreatedAt time.Time `json:"created_at"`
	// Unchanged is set on an upload that wrote nothing: the store already
	// held a ready document at the same path and name with the same bytes,
	// the same media type and the same encoding, read by the server's
	// current reader or a newer one. A document that an older version of
	// Plexon's reader read is read again by the same upload, which answers
	// as any replace: the same ID, Unchanged false. A file that failed is
	// read, and refused, again.
	Unchanged bool `json:"unchanged"`
}

// KnowledgeStoreDetail is a store with its documents, by path, then name.
type KnowledgeStoreDetail struct {
	Store KnowledgeStore `json:"store"`
	// Documents holds every document, failed ones included, and is empty
	// rather than nil.
	Documents []KnowledgeDocument `json:"documents"`
}

// orEmpty answers s, or an empty list for nil.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (s *KnowledgeStore) fill() { s.Aliases = orEmpty(s.Aliases) }

// KnowledgeStores lists your company's stores. It is free.
func (c *Client) KnowledgeStores(ctx context.Context) (*Knowledge, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	var out Knowledge
	if _, err := c.call(ctx, request{method: http.MethodGet, path: knowledgePath}, &out); err != nil {
		return nil, err
	}
	out.Stores = orEmpty(out.Stores)
	for i := range out.Stores {
		out.Stores[i].fill()
	}
	return &out, nil
}

// KnowledgeStore reads one store and its documents. It is free. An id that
// is not one of your company's stores answers [ErrKnowledgeStoreNotFound].
func (c *Client) KnowledgeStore(ctx context.Context, id string) (*KnowledgeStoreDetail, error) {
	p, err := c.storePath(id)
	if err != nil {
		return nil, err
	}
	var out KnowledgeStoreDetail
	if _, err := c.call(ctx, request{method: http.MethodGet, path: p}, &out); err != nil {
		return nil, err
	}
	out.Store.fill()
	out.Documents = orEmpty(out.Documents)
	return &out, nil
}

// storePath checks the key and the id and answers the store's path.
func (c *Client) storePath(id string) (string, error) {
	if err := c.money(); err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("plexon: a knowledge store id is needed")
	}
	return knowledgePath + "/" + url.PathEscape(id), nil
}

// knowledgeStorePatch is the body of a store's creation or change. A member
// that is not in the map is left as it is.
type knowledgeStorePatch map[string]any

// KnowledgeStoreChange is one change of [Client.CreateKnowledgeStore] or
// [Client.UpdateKnowledgeStore]. When two changes name the same member, the
// later one wins.
type KnowledgeStoreChange func(knowledgeStorePatch)

// WithStoreName sets the store's name: 1 to 120 characters of plain text.
func WithStoreName(name string) KnowledgeStoreChange {
	return func(p knowledgeStorePatch) { p["name"] = name }
}

// WithStoreSlug sets the store's slug: 1 to 64 lowercase letters, digits and
// single dashes, with no dash at either end. A store created with none gets
// one made from its name. A slug another store of your company uses as a slug
// or an alias answers [ErrKnowledgeSlugTaken].
func WithStoreSlug(slug string) KnowledgeStoreChange {
	return func(p knowledgeStorePatch) { p["slug"] = slug }
}

// WithStoreDescription sets the store's description: plain text of at most
// 1,000 characters. An empty one clears it.
func WithStoreDescription(description string) KnowledgeStoreChange {
	return func(p knowledgeStorePatch) { p["description"] = description }
}

// WithStoreAliases replaces the store's whole list of aliases with these: at
// most 64, each 1 to 128 letters, digits, dots, dashes and underscores. With
// no names it removes every alias, as [WithoutStoreAliases] does.
func WithStoreAliases(aliases ...string) KnowledgeStoreChange {
	list := append([]string{}, aliases...)
	return func(p knowledgeStorePatch) { p["aliases"] = list }
}

// WithoutStoreAliases removes every alias of the store.
func WithoutStoreAliases() KnowledgeStoreChange {
	return func(p knowledgeStorePatch) { p["aliases"] = []string{} }
}

// CreateKnowledgeStore creates an empty store named name and answers it. It
// is free. The changes may add a slug, a description and aliases; a
// [WithStoreName] among them replaces name. A company has at most 1,000
// stores.
func (c *Client) CreateKnowledgeStore(ctx context.Context, name string, changes ...KnowledgeStoreChange) (*KnowledgeStore, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, errors.New("plexon: a knowledge store needs a name")
	}
	body := knowledgeStorePatch{"name": name}
	for _, change := range changes {
		change(body)
	}
	return c.storeCall(ctx, request{method: http.MethodPost, path: knowledgePath, body: body})
}

// UpdateKnowledgeStore changes the members the changes name and answers the
// store after the change. It is free. What no change names is left as it is;
// with no change nothing is written and the store comes back as it was. The
// server checks every member before it writes any.
func (c *Client) UpdateKnowledgeStore(ctx context.Context, id string, changes ...KnowledgeStoreChange) (*KnowledgeStore, error) {
	p, err := c.storePath(id)
	if err != nil {
		return nil, err
	}
	body := knowledgeStorePatch{}
	for _, change := range changes {
		change(body)
	}
	return c.storeCall(ctx, request{method: http.MethodPut, path: p, body: body})
}

// RenameKnowledgeStore changes the store's name alone. It is
// [Client.UpdateKnowledgeStore] with [WithStoreName].
func (c *Client) RenameKnowledgeStore(ctx context.Context, id, name string) (*KnowledgeStore, error) {
	if name == "" {
		if err := c.money(); err != nil {
			return nil, err
		}
		return nil, errors.New("plexon: a knowledge store needs a name")
	}
	return c.UpdateKnowledgeStore(ctx, id, WithStoreName(name))
}

func (c *Client) storeCall(ctx context.Context, r request) (*KnowledgeStore, error) {
	var out KnowledgeStore
	if _, err := c.call(ctx, r, &out); err != nil {
		return nil, err
	}
	out.fill()
	return &out, nil
}

// DeleteKnowledgeStore deletes the store with every document in it. It is
// free and cannot be undone.
func (c *Client) DeleteKnowledgeStore(ctx context.Context, id string) error {
	p, err := c.storePath(id)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, request{method: http.MethodDelete, path: p}, nil)
	return err
}

// EmptyKnowledgeStore removes every document of a store and keeps the store:
// its ID, slug, name, description and aliases stay, so whatever names the
// store goes on finding it. It answers how many documents went, failed ones
// included, and 0 for a store that was already empty. It is free and cannot
// be undone.
//
// It is how a store's documents are replaced: empty it, then upload the new
// files with [Client.UploadKnowledgeDocument]. Until they are in, a search
// of the store finds nothing new, and for up to a minute it can still return
// passages of the removed documents. A store imported from OpenAI is an
// uploaded one afterwards: its SourceKind reads [KnowledgeSourceUpload]. Its
// aliases stay, the vector store's id among them, and while that alias is on
// the store a later import of that vector store lands in the same store.
func (c *Client) EmptyKnowledgeStore(ctx context.Context, id string) (removed int, err error) {
	p, err := c.storePath(id)
	if err != nil {
		return 0, err
	}
	var out struct {
		Removed int `json:"removed"`
	}
	if _, err := c.call(ctx, request{method: http.MethodPost, path: p + "/empty"}, &out); err != nil {
		return 0, err
	}
	return out.Removed, nil
}

// DeleteKnowledgeDocument deletes one document of a store. It is free. A
// document that is not in the store answers [ErrKnowledgeDocumentNotFound].
func (c *Client) DeleteKnowledgeDocument(ctx context.Context, storeID, documentID string) error {
	p, err := c.storePath(storeID)
	if err != nil {
		return err
	}
	if documentID == "" {
		return errors.New("plexon: a knowledge document id is needed")
	}
	_, err = c.call(ctx, request{method: http.MethodDelete, path: p + "/documents/" + url.PathEscape(documentID)}, nil)
	return err
}

// DownloadKnowledgeStore writes every document of a store to w as one zip and
// answers the bytes it wrote. It is free.
//
// An uploaded document comes back byte for byte, in its folder and under its
// own name, and a failed one is in the archive too. A document of the OpenAI
// import is the text OpenAI handed over, never the PDF or the Word file, so
// one whose name ends in another format's extension gets ".txt" added
// (price-list.pdf.txt). A name Windows cannot hold is respelled with
// underscores, and of two names that differ only in case one is numbered.
//
// Every refusal comes before the first byte, so nothing reaches w:
// [ErrKnowledgeStoreNotFound], or [ErrKnowledgeBusy] when the server already
// runs two downloads (try again in a minute) or the store was emptied just
// as the download began (try again). An error after that means what
// reached w is not a whole archive: the server ends a download it cannot
// finish by cutting the connection. It also ends one whose reader takes
// nothing for 30 seconds, or needs more than 30 minutes in all.
//
// A nil error means a whole archive. A body that ended quietly is checked
// for the end a zip has, and one without it answers an error that wraps
// [io.ErrUnexpectedEOF], with every byte that came already in w.
//
// The archive is not held in memory. It goes to w as it arrives, so w may be
// a file and the store may be large.
func (c *Client) DownloadKnowledgeStore(ctx context.Context, storeID string, w io.Writer) (int64, error) {
	p, err := c.storePath(storeID)
	if err != nil {
		return 0, err
	}
	if w == nil {
		return 0, errors.New("plexon: a writer for the archive is needed")
	}
	p += "/documents.zip"
	// A refusal is JSON, so the request takes both.
	resp, err := c.send(ctx, request{method: http.MethodGet, path: p, header: http.Header{"Accept": {"application/zip, application/json"}}})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	tail := &zipTail{w: w}
	n, err := io.Copy(tail, resp.Body)
	if err != nil {
		return n, fmt.Errorf("plexon: download %s: %w", p, err)
	}
	// The server's cut fails the read above. Something on the way can still
	// turn it into a quiet end, and then only the archive can say it is short.
	if !tail.whole() {
		return n, fmt.Errorf("plexon: download %s: the archive stopped before its end: %w", p, io.ErrUnexpectedEOF)
	}
	return n, nil
}

// What ends a zip. The end record is 22 bytes and then a comment of the
// length its last two bytes name. An archive too large for the record's
// 32-bit fields writes them full, keeps the real numbers in a 64-bit end
// record, and puts a 20-byte locator that names where that one starts right
// before the end record.
const (
	zipEndSize          = 22
	zipEndSignature     = 0x06054b50
	zipLocatorSize      = 20
	zipLocatorSignature = 0x07064b50
	zip64EndSignature   = 0x06064b50
	// zipTailSize is how much of an archive's end holds all of that.
	zipTailSize = zipEndSize + 0xFFFF + zipLocatorSize
)

// zipTail hands an archive on to w and keeps its last bytes, which is where
// a zip says whether it is whole: its directory and end record are written
// last, so an archive that stopped on the way has no end record of its own.
type zipTail struct {
	w    io.Writer
	n    int64 // the bytes handed on
	tail []byte
}

func (z *zipTail) Write(p []byte) (int, error) {
	n, err := z.w.Write(p)
	z.n += int64(n)
	if over := len(z.tail) + n - zipTailSize; over > 0 {
		z.tail = z.tail[:copy(z.tail, z.tail[min(over, len(z.tail)):])]
	}
	z.tail = append(z.tail, p[max(0, n-zipTailSize):n]...)
	return n, err
}

// whole reports whether what was handed on ends as a whole zip does: with
// the archive's own end record, and nothing after it but the comment that
// record announces.
//
// The record must be the archive's own. A Word file or a workbook is a zip
// itself, and one stored as it is ends with its own end record, so an archive
// that stopped right after such a file ends like a zip too. What tells them
// apart is where the record points: an archive's directory ends exactly where
// its end record starts, and a file inside the archive counts from its own
// first byte.
func (z *zipTail) whole() bool {
	t := z.tail
	base := z.n - int64(len(t)) // where the tail starts in the archive
	le := binary.LittleEndian
	for at := len(t) - zipEndSize; at >= 0; at-- {
		if le.Uint32(t[at:]) != zipEndSignature || at+zipEndSize+int(le.Uint16(t[at+20:])) != len(t) {
			continue
		}
		records, size, offset := le.Uint16(t[at+10:]), le.Uint32(t[at+12:]), le.Uint32(t[at+16:])
		if records != 0xFFFF && size != 0xFFFFFFFF && offset != 0xFFFFFFFF {
			if int64(offset)+int64(size) == base+int64(at) {
				return true
			}
			continue
		}
		locator := at - zipLocatorSize
		if locator < 0 || le.Uint32(t[locator:]) != zipLocatorSignature {
			continue
		}
		// The 64-bit record sits right before its locator, so it is in the
		// kept tail. A locator that names a place before the tail belongs to
		// a zip stored inside the archive, which counts from its own first
		// byte.
		end64 := int64(le.Uint64(t[locator+8:])) - base
		if end64 >= 0 && end64+4 <= int64(locator) && le.Uint32(t[end64:]) == zip64EndSignature {
			return true
		}
	}
	return false
}

// KnowledgeUpload is one file for [Client.UploadKnowledgeDocument].
type KnowledgeUpload struct {
	// File is the file's content, at most [MaxKnowledgeFileBytes]. Required.
	File io.Reader
	// Filename is the file's name, with no folder and no control character.
	// Required. The server picks the reader by the extension when it knows
	// it (.csv .docx .htm .html .json .markdown .md .pdf .text .tsv .txt
	// .xlsx), else by MediaType, else by the content: a PDF, a Word file or
	// a workbook is read under a name whose extension the server does not
	// know, or with no extension, when MediaType is empty. One exception: a
	// part whose MediaType is text/plain is read as plain text unless its
	// extension is a text format (.md .markdown .txt .text .html .htm .csv
	// .tsv .json), so a report.docx sent as text/plain is read as text. What
	// it cannot place answers [ErrKnowledgeFormatUnsupported].
	Filename string
	// Path is the folder inside the store, such as "safety/boats". Empty
	// puts the file at the top.
	Path string
	// Encoding is the character encoding of a text file that is not UTF-8,
	// such as windows-1253. Empty reads the text as UTF-8.
	Encoding string
	// MediaType is the file's media type, sent as it is given. Empty picks
	// it from the extension, and application/octet-stream for an extension
	// the library does not know. Set it for a text file whose name the
	// server does not place, such as README or notes.log: text/plain. The
	// same bytes sent again under another media type count as a new
	// version, not as unchanged.
	MediaType string
}

// MaxKnowledgeFileBytes is the largest file [Client.UploadKnowledgeDocument]
// sends, 50 MB: the most a Plexon server can be set to take. The server's
// own limit is lower, 25 MB unless Plexon changed it, and a file over it
// answers [ErrKnowledgeFileTooLarge].
const MaxKnowledgeFileBytes = 50 << 20

// knowledgeMediaTypes is the media type sent on the file part, by the
// file's extension in lowercase, when the upload names none. The server
// picks its reader by the extension first and keeps the type sent. Any
// other extension is sent as application/octet-stream: the server then
// reads a PDF, a Word file or a workbook by its content, and refuses text.
var knowledgeMediaTypes = map[string]string{
	".md":       "text/markdown",
	".markdown": "text/markdown",
	".txt":      "text/plain",
	".text":     "text/plain",
	".html":     "text/html",
	".htm":      "text/html",
	".csv":      "text/csv",
	".tsv":      "text/tab-separated-values",
	".json":     "application/json",
	".pdf":      "application/pdf",
	".docx":     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx":     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
}

// knowledgeMediaType is the media type sent for an upload: the one it
// names, else the one of its extension.
func knowledgeMediaType(up KnowledgeUpload) string {
	if up.MediaType != "" {
		return up.MediaType
	}
	if t, ok := knowledgeMediaTypes[strings.ToLower(path.Ext(up.Filename))]; ok {
		return t
	}
	return "application/octet-stream"
}

// UploadKnowledgeDocument reads a file into a store and answers the
// document. It is free. A file with the same path and name as a document of
// the store replaces it and keeps its id. When the store already holds a
// ready document there with the same bytes, media type and encoding, nothing
// is written and the answer has Unchanged set. The one exception: after a
// change of Plexon's reader, the first upload of the same bytes reads the
// document again and answers as a replace, and the next one is unchanged.
//
// The file is read whole into memory before it is sent, and one over
// [MaxKnowledgeFileBytes] is refused before anything is sent. The server's
// own limit is lower, 25 MB unless Plexon changed it: a file over it answers
// [ErrKnowledgeFileTooLarge] with LimitName "bytes" and leaves nothing in
// the store. The file must also fit in your company's storage
// ([ErrKnowledgeQuotaExceeded]) and in the store
// ([ErrKnowledgeStoreTooLarge]). An empty file, a name over 255 bytes, a
// Path that breaks its rule, an Encoding the server does not know and a
// store that already holds 10,000 documents answer an [*Error] with the key
// invalid_request (400) and the server's sentence.
//
// The server can hold the call up to 30 seconds for a free slot before it
// reads the body, and up to 60 seconds reading the file after it arrived, so
// give ctx about two minutes beyond the time the transfer takes. The body
// must keep arriving: a pause of 30 seconds, or 5 minutes in all, answers
// [ErrKnowledgeUploadTimeout], and the file can be sent again.
// [ErrKnowledgeBusy] means no slot freed up: try again in a minute.
//
// A file the reader cannot read is refused, and the refusal leaves a failed
// document in the store, named by its DocumentID. It counts against your
// company's storage until an upload of the same path and name replaces it,
// or [Client.DeleteKnowledgeDocument] deletes it:
//
//   - Text that is not UTF-8 answers a [*KnowledgeNotUTF8Error]. Send it
//     again with its Encoding.
//   - A PDF whose pages are images, with no text, answers a
//     [*KnowledgeScannedError].
//   - A file over a limit of the reader answers [ErrKnowledgeFileTooLarge]
//     with [Error.LimitName] set. Show the server's sentence: for a workbook
//     it says to upload the sheet as csv.
//   - Any other failure answers [ErrKnowledgeFileUnreadable].
func (c *Client) UploadKnowledgeDocument(ctx context.Context, storeID string, up KnowledgeUpload) (*KnowledgeDocument, error) {
	p, err := c.storePath(storeID)
	if err != nil {
		return nil, err
	}
	switch {
	case up.File == nil:
		return nil, errors.New("plexon: a knowledge upload needs a File")
	case up.Filename == "":
		return nil, errors.New("plexon: a knowledge upload needs a Filename")
	case strings.ContainsAny(up.Filename, `/\`):
		return nil, errors.New("plexon: a knowledge upload's Filename is a name with no folder: put the folder in Path")
	case strings.ContainsFunc(up.Filename, unicode.IsControl):
		return nil, errors.New("plexon: a knowledge upload's Filename may not hold a control character")
	case strings.ContainsFunc(up.MediaType, unicode.IsControl):
		return nil, errors.New("plexon: a knowledge upload's MediaType may not hold a control character")
	}
	form := c.hc.NewUploader()
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", multipart.FileContentDisposition("file", up.Filename))
	h.Set("Content-Type", knowledgeMediaType(up))
	part, err := form.Writer.CreatePart(h)
	if err != nil {
		return nil, fmt.Errorf("plexon: %w", err)
	}
	n, err := io.Copy(part, io.LimitReader(up.File, MaxKnowledgeFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("plexon: read the file: %w", err)
	}
	if n > MaxKnowledgeFileBytes {
		return nil, fmt.Errorf("plexon: the file is over %d bytes, the most an upload can carry (MaxKnowledgeFileBytes)", MaxKnowledgeFileBytes)
	}
	for _, f := range [...]struct{ name, value string }{{"path", up.Path}, {"encoding", up.Encoding}} {
		if f.value == "" {
			continue
		}
		if err := form.AddField(f.name, f.value); err != nil {
			return nil, fmt.Errorf("plexon: %w", err)
		}
	}
	var out KnowledgeDocument
	if _, err := c.call(ctx, request{method: http.MethodPost, path: p + "/documents", upload: form}, &out); err != nil {
		return nil, knowledgeUploadError(err)
	}
	return &out, nil
}

// knowledgeUploadError gives the two refusals that need their own handling
// their own type, by the key alone.
func knowledgeUploadError(err error) error {
	var pe *Error
	if !errors.As(err, &pe) {
		return err
	}
	switch pe.Key {
	case KeyKnowledgeFileNotUTF8:
		return &KnowledgeNotUTF8Error{Err: pe, DocumentID: pe.DocumentID}
	case KeyKnowledgeFileScanned:
		return &KnowledgeScannedError{Err: pe, DocumentID: pe.DocumentID}
	}
	return err
}

// KnowledgeNotUTF8Error is the refusal of a text file that is not UTF-8 when
// no Encoding was given. Send the file again with its [KnowledgeUpload]
// Encoding, such as windows-1253. errors.Is with [ErrKnowledgeFileNotUTF8]
// and errors.As with an [*Error] both hold.
//
// The failed document it leaves counts against your company's storage until
// the file is sent again under the same path and name, or
// [Client.DeleteKnowledgeDocument] deletes it by DocumentID.
type KnowledgeNotUTF8Error struct {
	Err *Error
	// DocumentID is the failed document the refusal left in the store. It is
	// empty when the store already held a ready reading of these same bytes
	// under the same path and name: nothing was written then, and there is
	// nothing to delete.
	DocumentID string
}

func (e *KnowledgeNotUTF8Error) Error() string {
	if e.Err == nil {
		return "plexon: the file is not UTF-8 text"
	}
	return e.Err.Error()
}

// Unwrap answers the [*Error] the server sent, or nil when there is none.
func (e *KnowledgeNotUTF8Error) Unwrap() error {
	if e.Err == nil {
		return nil
	}
	return e.Err
}

// KnowledgeScannedError is the refusal of a PDF whose pages are images, with
// no text to read. The server does not read text out of images: send a PDF
// that has its text. errors.Is with [ErrKnowledgeFileScanned] and errors.As
// with an [*Error] both hold.
//
// The failed document it leaves counts against your company's storage until
// a file is sent under the same path and name, or
// [Client.DeleteKnowledgeDocument] deletes it by DocumentID.
type KnowledgeScannedError struct {
	Err *Error
	// DocumentID is the failed document the refusal left in the store. It is
	// empty when the store already held a ready reading of these same bytes
	// under the same path and name: nothing was written then, and there is
	// nothing to delete.
	DocumentID string
}

func (e *KnowledgeScannedError) Error() string {
	if e.Err == nil {
		return "plexon: the PDF has no text to read"
	}
	return e.Err.Error()
}

// Unwrap answers the [*Error] the server sent, or nil when there is none.
func (e *KnowledgeScannedError) Unwrap() error {
	if e.Err == nil {
		return nil
	}
	return e.Err
}

// OpenAIImport names an OpenAI vector store to import into a knowledge
// store. Printed with %v, %+v, %#v or %s, logged with log/slog or
// marshalled to JSON it does not show APIKey: fmt and slog show "(hidden)"
// in its place, and JSON leaves it out. Other formatting verbs, such as %d,
// go through reflection and can print the key. The request body the import
// sends is built apart.
type OpenAIImport struct {
	// APIKey is an OpenAI key that can read the vector store. Required. It
	// is used for this one run and kept nowhere, by the server or by this
	// library.
	APIKey string `json:"-"`
	// VectorStoreID is the vector store's id, vs_ and up to 64 letters and
	// digits. Required.
	VectorStoreID string
	// Store is the store to import into: an id, a slug or an alias. Empty
	// uses the store an earlier import of this vector store made, else a new
	// store. Never together with Name.
	Store string
	// Name is the name of a new store. Empty takes the vector store's own
	// name. Never together with Store.
	Name string
	// Prune deletes the documents of this vector store whose file is gone
	// from it. Documents uploaded by hand or from another vector store are
	// never touched.
	Prune bool
}

// hiddenKey is what an OpenAIImport shows for a key that is set.
func (in OpenAIImport) hiddenKey() string {
	if in.APIKey == "" {
		return ""
	}
	return "(hidden)"
}

// String shows the import with its key hidden. It is what %v, %+v and %s
// print.
func (in OpenAIImport) String() string {
	return fmt.Sprintf("{APIKey:%s VectorStoreID:%s Store:%s Name:%s Prune:%t}",
		in.hiddenKey(), in.VectorStoreID, in.Store, in.Name, in.Prune)
}

// GoString shows the import with its key hidden. It is what %#v prints.
func (in OpenAIImport) GoString() string {
	return fmt.Sprintf("plexon.OpenAIImport{APIKey:%q, VectorStoreID:%q, Store:%q, Name:%q, Prune:%t}",
		in.hiddenKey(), in.VectorStoreID, in.Store, in.Name, in.Prune)
}

// LogValue shows the import to log/slog with its key hidden.
func (in OpenAIImport) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("api_key", in.hiddenKey()),
		slog.String("vector_store_id", in.VectorStoreID),
		slog.String("store", in.Store),
		slog.String("name", in.Name),
		slog.Bool("prune", in.Prune),
	)
}

// OpenAIImportFailure is one file of the vector store that was not stored:
// its name and a sentence that says why.
type OpenAIImportFailure struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// OpenAIImportResult is what an import did.
type OpenAIImportResult struct {
	// Store is the store the files went into, nil when the run was cut
	// short before one was picked.
	Store *KnowledgeStore `json:"store"`
	// Imported counts files stored, Skipped files the store already held,
	// read by the server's current reader or a newer one.
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
	// Failed lists the files not stored. It is empty rather than nil.
	Failed []OpenAIImportFailure `json:"failed"`
	// RemovedUpstream counts documents whose file is gone from the vector
	// store: deleted with Prune, kept without it.
	RemovedUpstream int `json:"removed_upstream"`
	// Done is false when the run stopped before the last file, for one of
	// two reasons. Its 10 minutes ran out: call the import again and it
	// picks up the rest. Or a limit stopped it (your company's storage, the
	// store's size or its 10,000 documents): the last entry of Failed says
	// which, and calling again stops at the same file until room is made.
	Done bool `json:"done"`
}

// ImportOpenAIVectorStore copies the files of an OpenAI vector store into a
// knowledge store and answers what it did, even when some files failed. It
// is free.
//
// A second import of the same vector store is a sync: files the store holds
// are skipped, new ones are added, and with Prune the ones gone from the
// vector store are deleted. After a change of Plexon's reader the first sync
// reads every file again and counts it in Imported, and the sync after it
// skips them. A run has 10 minutes. A run that stops early
// answers Done false and no error: when time ran out, calling it again picks
// up the rest; when a limit stopped it, the reason is the last entry of
// Failed, and calling again helps only after room is made. A loop that calls
// again should stop when a run stored nothing (Imported is 0).
//
// The key is sent to the Plexon server for this run alone and is never put
// into an error of this library. [ErrOpenAIKeyRefused] means OpenAI refused
// it; [ErrOpenAIVectorStoreNotFound] that the key cannot see that vector
// store; [ErrOpenAIUnreachable] that OpenAI could not be reached, and a
// later call may succeed. A third import while two are already running waits
// 30 seconds, then answers [ErrKnowledgeBusy] (503 knowledge_busy), which is
// retryable.
func (c *Client) ImportOpenAIVectorStore(ctx context.Context, in OpenAIImport) (*OpenAIImportResult, error) {
	if err := c.money(); err != nil {
		return nil, err
	}
	body := struct {
		APIKey        string `json:"api_key"`
		VectorStoreID string `json:"vector_store_id"`
		Store         string `json:"store,omitempty"`
		Name          string `json:"name,omitempty"`
		Prune         bool   `json:"prune,omitempty"`
	}{strings.TrimSpace(in.APIKey), strings.TrimSpace(in.VectorStoreID), in.Store, in.Name, in.Prune}
	switch {
	case body.APIKey == "":
		return nil, errors.New("plexon: an OpenAI import needs an APIKey")
	case body.VectorStoreID == "":
		return nil, errors.New("plexon: an OpenAI import needs a VectorStoreID")
	case in.Store != "" && in.Name != "":
		return nil, errors.New("plexon: an OpenAI import takes a Store to import into or a Name for a new store, not both")
	}
	var out OpenAIImportResult
	if _, err := c.call(ctx, request{method: http.MethodPost, path: knowledgePath + "/import/openai", body: body}, &out); err != nil {
		return nil, err
	}
	if out.Store != nil {
		out.Store.fill()
	}
	out.Failed = orEmpty(out.Failed)
	return &out, nil
}
