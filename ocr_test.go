package plexon_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

func TestOCRSendsTheFileAndDecodesThePages(t *testing.T) {
	c, fs := newClient(t, companyKey)
	body, _ := golden(t, "hosted_ocr_result.json")
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

	file := []byte("%PDF-1.7 \xff\xfe three scanned pages")
	res, err := c.Account("cust-4821").OCR(context.Background(), plexon.OCRRequest{File: file, Filename: "lab.pdf", MaxChars: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if res.PageCount != 3 || len(res.Pages) != 3 || res.Pages[0].Page != 1 || res.Pages[1].Text != "Glucose 92 mg/dL" || res.Truncated {
		t.Fatalf("result %+v", res)
	}
	if want := "Lab report\nPatient 4821\n\nGlucose 92 mg/dL\n\nSigned"; res.Text() != want {
		t.Errorf("Text() = %q, want %q", res.Text(), want)
	}

	sent := fs.Last()
	if sent.Header.Get("Mcp-Method") != "tools/call" || sent.Header.Get("Mcp-Name") != "plexon_ocr" || sent.Header.Get("X-Plexon-Handle") != "cust-4821" {
		t.Errorf("headers = %v", sent.Header)
	}
	params := sent.JSON(t)["params"].(map[string]any)
	args := params["arguments"].(map[string]any)
	got, err := base64.StdEncoding.DecodeString(args["file"].(string))
	if err != nil || !bytes.Equal(got, file) {
		t.Errorf("the file was not sent as standard base64: %v", err)
	}
	if params["name"] != "plexon_ocr" || args["filename"] != "lab.pdf" || args["max_chars"] != float64(1000) {
		t.Errorf("arguments = %v", args)
	}
	if _, has := args["url"]; has {
		t.Error("a call with a file must not send url")
	}
}

func TestOCRByAddressSendsNoFile(t *testing.T) {
	c, fs := newClient(t, companyKey)
	body, _ := golden(t, "hosted_ocr_result.json")
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, body))

	if _, err := c.Account("a").OCR(context.Background(), plexon.OCRRequest{URL: " https://files.example.com/lab.pdf?sig=1 "}); err != nil {
		t.Fatal(err)
	}
	args := fs.Last().JSON(t)["params"].(map[string]any)["arguments"].(map[string]any)
	if len(args) != 1 || args["url"] != "https://files.example.com/lab.pdf?sig=1" {
		t.Errorf("arguments = %v, want the address alone", args)
	}
}

func TestOCRRefusesABadRequestBeforeSending(t *testing.T) {
	c, fs := newClient(t, companyKey)
	acct := c.Account("a")
	for name, req := range map[string]plexon.OCRRequest{
		"nothing":   {},
		"both":      {File: []byte("x"), URL: "https://example.com/a.pdf"},
		"too large": {File: make([]byte, plexon.MaxOCRFileBytes+1)},
	} {
		if _, err := acct.OCR(context.Background(), req); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if n := len(fs.Requests()); n != 0 {
		t.Errorf("%d requests were sent for requests that cannot work", n)
	}
}

func TestOCRToolSentenceIsAToolError(t *testing.T) {
	c, fs := newClient(t, companyKey)
	const sentence = "This file could not be read. It may be damaged, protected by a password, longer than 1,000 pages, or not a PDF, Word, PowerPoint or image file."
	fs.On("POST /api/v1/mcp", fakeserver.JSON(200, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"`+sentence+`"}],"isError":true}}`))

	_, err := c.Account("a").OCR(context.Background(), plexon.OCRRequest{File: []byte("x")})
	var te *plexon.ToolError
	if !errors.As(err, &te) || te.Tool != plexon.OCRTool || te.Message != sentence || !strings.Contains(err.Error(), sentence) {
		t.Fatalf("got %v, want the tool's sentence as a ToolError", err)
	}
	var pe *plexon.Error
	if errors.As(err, &pe) {
		t.Error("a tool's own sentence is not an *Error: the call was served")
	}
}

func TestOCRRefusalBeforeTheToolIsAnError(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/mcp", fakeserver.JSON(429, `{"error":"rate_limited","message":"Too many large files are being read right now. Try again in a few seconds.","code":429}`, "Retry-After: 5"))
	_, err := c.Account("a").OCR(context.Background(), plexon.OCRRequest{File: []byte("x")})
	var pe *plexon.Error
	if !errors.Is(err, plexon.ErrRateLimited) || !errors.As(err, &pe) || pe.RetryAfter.Seconds() != 5 {
		t.Fatalf("got %v, want rate_limited with the wait", err)
	}
}
