package plexon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// OCRTool is the name of the hosted tool that reads the text of a document
// or a picture. [Account.OCR] calls it for you; the name is for offering the
// tool to a model, or for [Account.CallHostedTool].
const OCRTool = "plexon_ocr"

// MaxOCRFileBytes is the largest file [OCRRequest.File] may hold, 45 MB. A
// larger file, up to 100 MB, goes by address in [OCRRequest.URL].
const MaxOCRFileBytes = 45 << 20

// OCRRequest names the file to read. Set File or URL, not both.
type OCRRequest struct {
	// File is the file's bytes: a PDF, a Word or PowerPoint file, or a
	// picture (PNG, JPEG, WebP, GIF, BMP, TIFF), at most [MaxOCRFileBytes].
	// The format is read from the content.
	File []byte
	// Filename is the file's name, such as scan.pdf. Optional.
	Filename string
	// URL is the file's address instead of its bytes. It must be on the
	// public web and answer a plain GET with no sign-in, so a signed link
	// from your storage works and a link behind a login does not. The file
	// may be up to 100 MB and must download within 90 seconds.
	URL string
	// MaxChars is the most characters of text to return for the whole
	// document, 1,000 to 2,000,000. Zero is the server's default, 200,000.
	// It bounds the answer, not the charge.
	MaxChars int
}

// OCRPage is the text of one page.
type OCRPage struct {
	// Page is the page's number in the file, starting at 1.
	Page int `json:"page"`
	// Text is the page's text.
	Text string `json:"text"`
	// Truncated is true when this page's text is not whole.
	Truncated bool `json:"truncated,omitempty"`
}

// OCRResult is the text of a document.
type OCRResult struct {
	// PageCount is how many pages were read, and charged. It can be more
	// than len(Pages): pages past MaxChars are left out of the answer.
	PageCount int `json:"page_count"`
	// Pages are the pages in order.
	Pages []OCRPage `json:"pages"`
	// Truncated is true when MaxChars cut the answer, and TotalChars is
	// then the length of the whole text in characters.
	Truncated  bool `json:"truncated,omitempty"`
	TotalChars int  `json:"total_chars,omitempty"`
}

// Text answers the pages' text in order, a blank line between two pages.
func (r *OCRResult) Text() string {
	parts := make([]string, len(r.Pages))
	for i, p := range r.Pages {
		parts[i] = p.Text
	}
	return strings.Join(parts, "\n\n")
}

// ToolError is a hosted tool saying it could not do what was asked: a file
// it cannot read, an address it cannot reach, arguments it does not take.
// Message is the tool's own sentence. Nothing was charged for the call.
//
// It is not an [*Error]: the call reached the tool and the tool answered. A
// refusal before the tool ran (no credits, a rate limit) and a failure of
// the tool on the server are an [*Error].
type ToolError struct {
	Tool    string
	Message string
}

func (e *ToolError) Error() string { return "plexon: " + e.Tool + ": " + e.Message }

// ocrArgs is the tool's arguments on the wire, field for field an OCRRequest
// (OCR converts one to the other, so the two must stay in step). A []byte
// encodes as standard
// base64, which is what the tool takes.
type ocrArgs struct {
	File     []byte `json:"file,omitempty"`
	Filename string `json:"filename,omitempty"`
	URL      string `json:"url,omitempty"`
	MaxChars int    `json:"max_chars,omitempty"`
}

// OCR reads the text of a document or a picture: a scanned PDF, a photo of
// a page, a screenshot, a Word or PowerPoint file, up to 1,000 pages.
//
// It costs 0.036 credits for each page that was read, 36 credits for 1,000
// pages, also for the pages MaxChars leaves out of the answer. A file that
// could not be read, a download that failed and a call Plexon refused cost
// nothing. The answer does not carry the cost: it is one row of the
// account's history, with the task ocr and a note that says how many pages.
// Pay as you go accounts only.
//
// A long file can take three minutes to read, and up to 350 seconds with a
// slow download in front, so give ctx at least that. A call you cancel, or
// one your deadline cuts, still runs to its end on Plexon and is charged for
// the pages it read.
//
// A file the tool cannot read is a [*ToolError] with the tool's sentence
// (damaged, protected by a password, too many pages, not a format it
// takes, an address that is not public). A refusal before the tool ran is an
// [*Error] with the key feature_not_included (403), credits_exhausted (402),
// credits_in_use (429), credits_unavailable (503), rate_limited (429, also
// when the server is reading too many large files at once: wait as
// RetryAfter says) or request_too_large (413).
//
// The file goes to a text recognition service outside Plexon, and Plexon
// keeps no copy of it or of the text. The text is what was on the page:
// treat it as you treat what a customer writes, since a document can hold
// words meant to steer a model.
func (a *Account) OCR(ctx context.Context, req OCRRequest) (*OCRResult, error) {
	req.URL = strings.TrimSpace(req.URL)
	switch {
	case len(req.File) == 0 && req.URL == "":
		return nil, errors.New("plexon: OCR needs a File or a URL")
	case len(req.File) > 0 && req.URL != "":
		return nil, errors.New("plexon: OCR takes a File or a URL, not both")
	case len(req.File) > MaxOCRFileBytes:
		return nil, fmt.Errorf("plexon: the file is %d bytes, over the %d a call can carry; send its address in URL instead", len(req.File), MaxOCRFileBytes)
	}
	out, err := a.CallHostedTool(ctx, OCRTool, ocrArgs(req))
	if err != nil {
		return nil, err
	}
	if out.IsError {
		return nil, &ToolError{Tool: OCRTool, Message: out.Text()}
	}
	var res OCRResult
	if err := json.Unmarshal(out.StructuredContent, &res); err != nil {
		return nil, fmt.Errorf("plexon: decode %s result: %w", OCRTool, err)
	}
	return &res, nil
}
