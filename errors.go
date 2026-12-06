package plexon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrorKey is the stable name of a failure: the "error" field of an error
// body, or the "kind" of an error event on a stream. Branch on it, never on
// the status or the message.
type ErrorKey string

// The keys the API answers with.
const (
	KeyUnauthorized               ErrorKey = "unauthorized"
	KeyAccessKeyInvalid           ErrorKey = "access_key_invalid"
	KeyHandleRequired             ErrorKey = "handle_required"
	KeyInvalidCursor              ErrorKey = "invalid_cursor"
	KeyInvalidRange               ErrorKey = "invalid_range"
	KeyInvalidCustomer            ErrorKey = "invalid_customer"
	KeyInvalidHandle              ErrorKey = "invalid_handle"
	KeyPaygNotEnabled             ErrorKey = "payg_not_enabled"
	KeyAccountDisabled            ErrorKey = "account_disabled"
	KeyAccountLeftCompany         ErrorKey = "account_left_company"
	KeyCannotManageKeys           ErrorKey = "key_cannot_manage_keys"
	KeyCannotSetPassword          ErrorKey = "key_cannot_set_password"
	KeyAccessKeyPlan              ErrorKey = "access_key_plan"
	KeyAccessKeyScope             ErrorKey = "access_key_scope"
	KeyFeatureNotIncluded         ErrorKey = "feature_not_included"
	KeyInvalidRequest             ErrorKey = "invalid_request"
	KeyInvalidAmount              ErrorKey = "invalid_amount"
	KeyNoteTooLong                ErrorKey = "note_too_long"
	KeyInvalidGroup               ErrorKey = "invalid_group"
	KeyWeakPassword               ErrorKey = "weak_password"
	KeyValidationError            ErrorKey = "validation_error"
	KeyResponseFormatUnsupported  ErrorKey = "response_format_unsupported"
	KeyPromptTooLong              ErrorKey = "prompt_too_long"
	KeyProviderRejected           ErrorKey = "provider_rejected"
	KeyVoiceUnavailable           ErrorKey = "voice_unavailable"
	KeyCompanyBalanceInsufficient ErrorKey = "company_balance_insufficient"
	KeyCreditsExhausted           ErrorKey = "credits_exhausted"
	KeyAccountNotFound            ErrorKey = "account_not_found"
	KeyGroupNotFound              ErrorKey = "group_not_found"
	KeyContextWindowExceeded      ErrorKey = "context_window_exceeded"
	KeyRequestTooLarge            ErrorKey = "request_too_large"
	KeyMethodNotAllowed           ErrorKey = "method_not_allowed"
	KeyImageReferencesUnavailable ErrorKey = "image_references_unavailable"
	KeyNotFound                   ErrorKey = "not found"
	KeyEmailTaken                 ErrorKey = "email_taken"
	KeyHandleTaken                ErrorKey = "handle_taken"
	KeyNotPayg                    ErrorKey = "not_payg"
	KeyIdempotencyKeyReused       ErrorKey = "idempotency_key_reused"
	KeyCreditsInUse               ErrorKey = "credits_in_use"
	KeyRateLimited                ErrorKey = "rate_limited"
	KeyDailyLimitExceeded         ErrorKey = "daily_limit_exceeded"
	KeyInternalError              ErrorKey = "internal_error"
	KeyInternalErrorSpaced        ErrorKey = "internal error"
	KeyProcessingFailed           ErrorKey = "processing_failed"
	KeySummarizerFailed           ErrorKey = "api_error_summarizer"
	KeyModelUnavailable           ErrorKey = "model_unavailable"
	KeyClinicalModelNotEnabled    ErrorKey = "clinical_model_not_enabled"
	KeyGenerationFailed           ErrorKey = "generation_failed"
	KeyImageFailed                ErrorKey = "image_failed"
	KeyImageBusy                  ErrorKey = "image_busy"
	KeyImageOutcomeUnknown        ErrorKey = "image_outcome_unknown"
	KeyVideoFailed                ErrorKey = "video_failed"
	KeyVideoBusy                  ErrorKey = "video_busy"
	KeyVideoOutcomeUnknown        ErrorKey = "video_outcome_unknown"
	KeyMusicFailed                ErrorKey = "music_failed"
	KeyTTSFailed                  ErrorKey = "tts_failed"
	KeyTranscribeFailed           ErrorKey = "transcribe_failed"
	KeyCreditsUnavailable         ErrorKey = "credits_unavailable"
	KeyServerRestarting           ErrorKey = "server_restarting"
)

// The keys of the knowledge store routes and the import from OpenAI.
const (
	// KeyKnowledgeStoreNotFound answers a store id that is not one of your
	// company's stores. Another company's store reads the same.
	KeyKnowledgeStoreNotFound ErrorKey = "knowledge_store_not_found"
	// KeyKnowledgeDocumentNotFound answers a document id that is not in the
	// store.
	KeyKnowledgeDocumentNotFound ErrorKey = "knowledge_document_not_found"
	// KeyKnowledgeSlugTaken answers a slug or an alias that another store of
	// your company already uses.
	KeyKnowledgeSlugTaken ErrorKey = "knowledge_slug_taken"
	// KeyKnowledgeFileTooLarge answers a file over one of the limits.
	// [Error.LimitName] names which: "bytes" is the size of the file itself
	// and leaves nothing in the store; any other name is a limit of the
	// reader, and [Error.DocumentID] is then the failed document it left.
	KeyKnowledgeFileTooLarge ErrorKey = "knowledge_file_too_large"
	// KeyKnowledgeQuotaExceeded answers an upload when your company's
	// storage is full. An import does not answer it: the limit ends the run
	// with Done false and the reason as the last of its Failed entries.
	KeyKnowledgeQuotaExceeded ErrorKey = "knowledge_quota_exceeded"
	// KeyKnowledgeStoreTooLarge answers an upload this store cannot take:
	// put it in another store. An import stops the same way as for the
	// storage, with no error.
	KeyKnowledgeStoreTooLarge ErrorKey = "knowledge_store_too_large"
	// KeyKnowledgeFormatUnsupported answers a file the server cannot place
	// by its extension, its media type or its content.
	KeyKnowledgeFormatUnsupported ErrorKey = "knowledge_format_unsupported"
	// KeyKnowledgeFileUnreadable answers a file the reader failed on. It
	// leaves a failed document, named by [Error.DocumentID].
	KeyKnowledgeFileUnreadable ErrorKey = "knowledge_file_unreadable"
	// KeyKnowledgeFileNotUTF8 answers text that is not UTF-8 when no encoding
	// was named. Send the file again with its encoding.
	KeyKnowledgeFileNotUTF8 ErrorKey = "knowledge_file_not_utf8"
	// KeyKnowledgeFileScanned answers a PDF whose pages are images, with no
	// text to read.
	KeyKnowledgeFileScanned ErrorKey = "knowledge_file_scanned"
	// KeyKnowledgeUploadTimeout answers an upload whose body stopped
	// arriving. Send it again.
	KeyKnowledgeUploadTimeout ErrorKey = "knowledge_upload_timeout"
	// KeyKnowledgeBusy answers when the server is reading other documents.
	// Try again in a minute.
	KeyKnowledgeBusy ErrorKey = "knowledge_busy"
	// KeyKnowledgeUnavailable answers when the server has no knowledge
	// stores. Trying again does not help.
	KeyKnowledgeUnavailable ErrorKey = "knowledge_unavailable"
	// KeyOpenAIKeyRefused answers an import whose OpenAI key OpenAI refused.
	KeyOpenAIKeyRefused ErrorKey = "openai_key_refused"
	// KeyOpenAIVectorStoreNotFound answers a vector store id OpenAI does not
	// know for that key.
	KeyOpenAIVectorStoreNotFound ErrorKey = "openai_vector_store_not_found"
	// KeyOpenAIUnreachable answers when OpenAI could not be reached. Try
	// again.
	KeyOpenAIUnreachable ErrorKey = "openai_unreachable"
)

// Error is a failure the server reported, either as an HTTP status with an
// error body or as an error event on a stream that had already opened.
// [Client.FindAccount] also answers one, for a handle with no account.
//
// Compare with errors.Is against a value that carries only a key:
//
//	if errors.Is(err, plexon.ErrCreditsExhausted) { ... }
type Error struct {
	// Status is the HTTP status. On a stream it is the status the event
	// carried, or 0 when it carried none.
	Status int
	// Key names the failure. It is empty for a stream error with no kind
	// (a model that refused a clip, a song or a reading that failed) and
	// for a protocol error of the hosted tools route.
	Key ErrorKey
	// Message is a sentence for a developer. It is not written for an end
	// user: show your own words chosen by Key.
	Message string
	// RetryAfter is how long the server asked you to wait, when it said.
	RetryAfter time.Duration
	// ResetsAt and Window come with a daily limit. ResetsAt also comes with
	// a CompanyLimit of member or share: the start of next month.
	ResetsAt time.Time
	Window   string
	// Limit and Count come with a prompt that is too long.
	Limit, Count int
	// CompanyLimit comes with [KeyCreditsExhausted] when one of your
	// company's desktop access limits stopped the call. Only a person's own
	// use meets it: a call with a user key the person made themselves. A
	// call with your company key never does, and neither does one with a
	// user key your company made: the pool alone bounds those. A refusal
	// that arrives on a stream that is already open carries the sentence in
	// Message and no CompanyLimit (InStream is then true).
	CompanyLimit CompanyLimit
	// Uncounted is set on a clip whose outcome is unknown and was not
	// counted against the day's limit.
	Uncounted bool
	// RPCCode is the JSON-RPC code of a protocol error from the hosted
	// tools route, or 0.
	RPCCode int
	// InStream reports that the stream had opened before the failure. A
	// paid call that failed this way may still have been charged: on a chat
	// stream by key, Charged says whether it was.
	InStream bool
	// DocumentID comes with a refusal of a knowledge upload that left a
	// failed document in the store: its id. Sending a file with the same path
	// and name again replaces that document. It is empty when the store
	// already held a ready reading of the same bytes under the same path and
	// name, which the refusal left as it was.
	DocumentID string
	// LimitName comes with [KeyKnowledgeFileTooLarge] and names the limit the
	// file is over, such as "bytes" or "archive_bytes". It is a word, kept
	// apart from Limit, which is a number.
	LimitName string
	// Charged says whether a chat call that failed was charged: true when
	// something was charged for it, false when nothing was, so sending the
	// same turn again is paid once. Nil is not false: it means the server
	// could not say (a charge it tried to write did not come back clean), or
	// the server is older than the member. Look for the debit in
	// [Client.AccountHistory] then. It rides a chat or summary failure by key
	// that reached the models: the failure body of a call that is not
	// streamed and the error event of a chat stream alike. On a stream, true
	// can mean a part of the reply the model had begun, and the metered event
	// just before the error, when one came, gives what that part cost. An
	// earlier step of the same turn can be charged with no event, so the
	// account's history holds the whole charge. The server's own refusals of
	// the request before any model (a validation error, a credits refusal)
	// carry none, and nothing was charged for them. A credits refusal partway
	// through a call carries the member when the server can say. When it
	// cannot, it has none, like the refusal before any model, so a missing
	// member never means that nothing was charged. A stream cut by a Plexon
	// update ([KeyServerRestarting]) carries none either: the part already
	// produced is charged after the event is written. The picture, clip,
	// speech and song streams never carry it.
	Charged *bool
}

// CompanyLimit names the desktop access limit that stopped a call. A refusal
// that arrives on a stream that is already open carries the sentence and no
// CompanyLimit ([Error.InStream] is then true).
type CompanyLimit string

const (
	// CompanyLimitMember is the person's own monthly amount: it stopped the
	// call, either used up or with less left than the call needs.
	CompanyLimitMember CompanyLimit = "member"
	// CompanyLimitShare is the company's monthly share for the desktop app:
	// it stopped the call, either used up or with less left than the call
	// needs.
	CompanyLimitShare CompanyLimit = "share"
	// CompanyLimitOff is desktop access turned off. It carries no ResetsAt.
	CompanyLimitOff CompanyLimit = "off"
)

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("plexon: ")
	switch {
	case e.Key != "":
		b.WriteString(string(e.Key))
	case e.RPCCode != 0:
		fmt.Fprintf(&b, "tools error %d", e.RPCCode)
	default:
		b.WriteString("error")
	}
	if e.Status != 0 {
		fmt.Fprintf(&b, " (%d)", e.Status)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	return b.String()
}

// Is reports whether target is an [*Error] with the same key, so the
// package's Err values work with errors.Is.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Key != "" && t.Key == e.Key
}

// Retryable reports whether the same call may succeed later without any
// change on your side. The library never retries by itself: a paid model call
// takes no idempotency key, so decide with what you know about the call. An
// [*Error] that came before the stream opened usually charged nothing. On a
// failed chat call by key, streamed or not, [Error.Charged] says whether it
// did, and nil means the server could not say.
//
// A daily limit answers false: the call does succeed later, but only after
// ResetsAt, which is hours away.
func (e *Error) Retryable() bool {
	if e.RPCCode != 0 && e.Status == http.StatusOK {
		// A hosted tool that failed on the server: send the call again
		// shortly.
		return true
	}
	switch e.Key {
	case KeyServerRestarting, KeyRateLimited, KeyCreditsInUse, KeyProcessingFailed,
		KeySummarizerFailed, KeyInternalError, KeyInternalErrorSpaced, KeyGenerationFailed,
		KeyImageFailed, KeyImageBusy, KeyVideoFailed, KeyVideoBusy, KeyMusicFailed,
		KeyTTSFailed, KeyTranscribeFailed, KeyCreditsUnavailable,
		KeyKnowledgeBusy, KeyKnowledgeUploadTimeout, KeyOpenAIUnreachable:
		return true
	}
	return false
}

// Values to compare against with errors.Is. Each carries only its key.
var (
	ErrUnauthorized       = &Error{Key: KeyUnauthorized}
	ErrAccessKeyInvalid   = &Error{Key: KeyAccessKeyInvalid}
	ErrCreditsExhausted   = &Error{Key: KeyCreditsExhausted}
	ErrCreditsInUse       = &Error{Key: KeyCreditsInUse}
	ErrAccountNotFound    = &Error{Key: KeyAccountNotFound}
	ErrGroupNotFound      = &Error{Key: KeyGroupNotFound}
	ErrNotFound           = &Error{Key: KeyNotFound}
	ErrContextWindow      = &Error{Key: KeyContextWindowExceeded}
	ErrDailyLimit         = &Error{Key: KeyDailyLimitExceeded}
	ErrRateLimited        = &Error{Key: KeyRateLimited}
	ErrServerRestarting   = &Error{Key: KeyServerRestarting}
	ErrProcessingFailed   = &Error{Key: KeyProcessingFailed}
	ErrModelUnavailable   = &Error{Key: KeyModelUnavailable}
	ErrValidation         = &Error{Key: KeyValidationError}
	ErrReserveTooLow      = &Error{Key: KeyCompanyBalanceInsufficient}
	ErrIdempotencyReused  = &Error{Key: KeyIdempotencyKeyReused}
	ErrEmailTaken         = &Error{Key: KeyEmailTaken}
	ErrHandleTaken        = &Error{Key: KeyHandleTaken}
	ErrPaygNotEnabled     = &Error{Key: KeyPaygNotEnabled}
	ErrAccountDisabled    = &Error{Key: KeyAccountDisabled}
	ErrAccountLeftCompany = &Error{Key: KeyAccountLeftCompany}

	ErrKnowledgeStoreNotFound     = &Error{Key: KeyKnowledgeStoreNotFound}
	ErrKnowledgeDocumentNotFound  = &Error{Key: KeyKnowledgeDocumentNotFound}
	ErrKnowledgeSlugTaken         = &Error{Key: KeyKnowledgeSlugTaken}
	ErrKnowledgeFileTooLarge      = &Error{Key: KeyKnowledgeFileTooLarge}
	ErrKnowledgeQuotaExceeded     = &Error{Key: KeyKnowledgeQuotaExceeded}
	ErrKnowledgeStoreTooLarge     = &Error{Key: KeyKnowledgeStoreTooLarge}
	ErrKnowledgeFormatUnsupported = &Error{Key: KeyKnowledgeFormatUnsupported}
	ErrKnowledgeFileUnreadable    = &Error{Key: KeyKnowledgeFileUnreadable}
	ErrKnowledgeFileNotUTF8       = &Error{Key: KeyKnowledgeFileNotUTF8}
	ErrKnowledgeFileScanned       = &Error{Key: KeyKnowledgeFileScanned}
	ErrKnowledgeUploadTimeout     = &Error{Key: KeyKnowledgeUploadTimeout}
	ErrKnowledgeBusy              = &Error{Key: KeyKnowledgeBusy}
	ErrKnowledgeUnavailable       = &Error{Key: KeyKnowledgeUnavailable}
	ErrOpenAIKeyRefused           = &Error{Key: KeyOpenAIKeyRefused}
	ErrOpenAIVectorStoreNotFound  = &Error{Key: KeyOpenAIVectorStoreNotFound}
	ErrOpenAIUnreachable          = &Error{Key: KeyOpenAIUnreachable}
)

// ErrStreamCut is returned, alone or wrapped around the transport's error,
// when a stream ended with neither its closing marker nor an error event: the
// connection was lost on the way. A paid call
// cut this way is still finished and charged by the server; its cost is the
// debit in the account's history ([Client.AccountHistory]).
var ErrStreamCut = errors.New("plexon: the stream ended before it was complete")

// ErrIdleTimeout is returned when a stream stayed silent for longer than the
// client's idle timeout. The same charging rule as [ErrStreamCut] applies.
var ErrIdleTimeout = errors.New("plexon: the stream went silent")

// errorBody is every field an error body or an error event may carry. Error
// is raw because the hosted tools route answers a JSON-RPC object there.
type errorBody struct {
	Error      json.RawMessage `json:"error"`
	Message    string          `json:"message"`
	Code       int             `json:"code"`
	Kind       string          `json:"kind"`
	Status     int             `json:"status"`
	RetryAfter int             `json:"retry_after"`
	ResetsAt   string          `json:"resets_at"`
	Window     string          `json:"window"`
	Limit      int             `json:"limit"`
	Count      int             `json:"count"`
	Uncounted  bool            `json:"uncounted"`
	// CompanyLimit is a word where Limit, on the same body, is a number.
	CompanyLimit string `json:"company_limit"`
	// DocumentID and LimitName come on a knowledge upload's refusal.
	// LimitName is a word too, a member apart from Limit.
	DocumentID string `json:"document_id"`
	LimitName  string `json:"limit_name"`
	// Charged is raw so a value that is not a boolean is dropped alone,
	// rather than failing the whole body and losing its key.
	Charged json.RawMessage `json:"charged"`
}

func (b errorBody) fill(e *Error) {
	if b.ResetsAt != "" {
		if t, err := time.Parse(time.RFC3339, b.ResetsAt); err == nil {
			e.ResetsAt = t
		}
	}
	e.Window, e.Limit, e.Count, e.Uncounted = b.Window, b.Limit, b.Count, b.Uncounted
	e.CompanyLimit = CompanyLimit(b.CompanyLimit)
	e.DocumentID, e.LimitName = b.DocumentID, b.LimitName
	// A null leaves the pointer nil, as no key does. The decode goes to a
	// local, since a failed one may have set the pointer already.
	if charged := (*bool)(nil); len(b.Charged) > 0 && json.Unmarshal(b.Charged, &charged) == nil {
		e.Charged = charged
	}
	if b.RetryAfter > 0 {
		e.RetryAfter = time.Duration(b.RetryAfter) * time.Second
	}
}

// errorFromResponse reads a non-2xx answer. A body that is not Plexon's error
// shape (the hosted tools route answers plain text and JSON-RPC errors for
// protocol mistakes) is kept as the message.
func errorFromResponse(resp *http.Response) *Error {
	e := &Error{Status: resp.StatusCode}
	if s := resp.Header.Get("Retry-After"); s != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 {
			e.RetryAfter = time.Duration(n) * time.Second
		}
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var b errorBody
	if json.Unmarshal(raw, &b) != nil {
		e.Message = strings.TrimSpace(string(raw))
		return e
	}
	var key string
	var rpc struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	switch {
	case json.Unmarshal(b.Error, &key) == nil:
		e.Key, e.Message = ErrorKey(key), b.Message
	case json.Unmarshal(b.Error, &rpc) == nil && rpc.Code != 0:
		e.RPCCode, e.Message = rpc.Code, rpc.Message
	default:
		e.Message = strings.TrimSpace(string(raw))
	}
	retry := e.RetryAfter
	b.fill(e)
	if e.RetryAfter == 0 {
		e.RetryAfter = retry
	}
	return e
}

// errorFromEvent turns the error event of a stream into an [*Error].
func errorFromEvent(data []byte) *Error {
	e := &Error{InStream: true}
	var b errorBody
	if json.Unmarshal(data, &b) != nil {
		e.Message = string(data)
		return e
	}
	_ = json.Unmarshal(b.Error, &e.Message)
	e.Key, e.Status = ErrorKey(b.Kind), b.Status
	b.fill(e)
	return e
}
