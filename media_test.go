package plexon_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hellenic-development/plexon-go"
	"github.com/hellenic-development/plexon-go/internal/fakeserver"
)

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestImage(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/image", fakeserver.Stream(
		`data:{"type":"image_start","service_tier":"premium","resolution":"1K"}`,
		`data:{"type":"image_done","url":"https://cdn.example/p.png","revised_prompt":"A watercolour","size":"880x1184","metered":{"cost":3,"cost_microcredits":3447200,"rate_card":"flat","included_used":0,"included_limit":0,"purchased":0,"pool":19996}}`,
		`data:[DONE]`,
	))
	img, err := c.Account("a").Image(context.Background(), plexon.ImageRequest{Prompt: "A lighthouse", AspectRatio: "3:4"})
	if err != nil {
		t.Fatal(err)
	}
	if img.URL != "https://cdn.example/p.png" || img.Size != "880x1184" || img.Metered.Cost != 3 || len(img.Marketplaces) != 2 {
		t.Errorf("image = %+v", img)
	}
	if got := string(fs.Last().Body); got != `{"prompt":"A lighthouse","aspect_ratio":"3:4"}` {
		t.Errorf("body = %s", got)
	}
}

func TestImageWithNoDoneEventIsNoPicture(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/image",
		fakeserver.Stream(`data:{"type":"image_start","resolution":"1K"}`, `data:[DONE]`),
		fakeserver.Stream(`data:{"type":"image_start","resolution":"1K"}`, `data:{"type":"error","error":"The outcome is unknown.","kind":"image_outcome_unknown","is_done":true}`),
		fakeserver.Error(503, "image_busy", "Pictures are busy."),
	)
	acct := c.Account("a")
	if _, err := acct.Image(context.Background(), plexon.ImageRequest{Prompt: "x"}); !errors.Is(err, plexon.ErrStreamCut) {
		t.Errorf("err = %v", err)
	}
	var pe *plexon.Error
	if _, err := acct.Image(context.Background(), plexon.ImageRequest{Prompt: "x"}); !errors.As(err, &pe) || pe.Key != plexon.KeyImageOutcomeUnknown || !pe.InStream {
		t.Errorf("err = %v", err)
	}
	if _, err := acct.Image(context.Background(), plexon.ImageRequest{Prompt: "x"}); !errors.As(err, &pe) || pe.Key != plexon.KeyImageBusy || pe.InStream || !pe.Retryable() {
		t.Errorf("err = %v", err)
	}
}

func TestVideoProgress(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/video", fakeserver.Stream(
		`data:{"type":"video_start","service_tier":"premium","duration":6,"resolution":"768P","aspect_ratio":"16:9"}`,
		`data:{"type":"video_progress","status":"Queued"}`,
		`: plexon-keepalive`,
		`data:{"type":"video_progress","status":"Processing","elapsed_ms":10000}`,
		`data:{"type":"video_done","url":"https://cdn.example/v.mp4","metered":{"cost":77,"cost_microcredits":76800000,"rate_card":"flat","purchased":0,"pool":19890}}`,
		`data:[DONE]`,
	))
	s, err := c.Account("a").VideoStream(context.Background(), plexon.VideoRequest{Prompt: "Waves", Duration: 6})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var seen []string
	for s.Next() {
		ev := s.Event()
		switch {
		case ev.Start != nil:
			seen = append(seen, fmt.Sprintf("start %ds", ev.Start.Duration))
		case ev.Progress != nil:
			seen = append(seen, fmt.Sprintf("%s %v", ev.Progress.Status, ev.Progress.Elapsed))
		case ev.Done != nil:
			seen = append(seen, fmt.Sprintf("done %d", ev.Done.Metered.Cost))
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seen, ", "); got != "start 6s, Queued 0s, Processing 10s, done 77" {
		t.Errorf("events = %s", got)
	}
}

// wav answers a minimal wav whose two sizes are placeholders, as a streamed
// one arrives.
func wav(samples []byte) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(0xFFFFFFFF))
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	b.Write(make([]byte, 16))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(0xFFFFFFFF))
	b.Write(samples)
	return b.Bytes()
}

func TestMusicJoinsSlicesInOrderAndFixesTheWAV(t *testing.T) {
	file := wav(bytes.Repeat([]byte{1, 2}, 50))
	part1, part2, part3 := file[:40], file[40:90], file[90:]
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/music", fakeserver.Stream(
		`data:{"type":"music_start","format":"wav","service_tier":"premium"}`,
		`data:{"type":"music_audio","seq":2,"audio_base64":"`+b64(part2)+`"}`,
		`data:{"type":"music_audio","seq":1,"audio_base64":"`+b64(part1)+`"}`,
		`data:{"type":"music_audio","seq":3,"audio_base64":"`+b64(part3)+`"}`,
		fmt.Sprintf(`data:{"type":"music_done","format":"wav","duration_ms":197984,"sample_rate":44100,"bitrate":256000,"channels":2,"size_bytes":%d,"metered":{"cost":24,"cost_microcredits":24000000,"rate_card":"flat","purchased":0,"pool":19967}}`, len(file)),
		`data:[DONE]`,
	))
	song, err := c.Account("a").Music(context.Background(), plexon.MusicRequest{Style: "Slow piano", Instrumental: true, Audio: &plexon.AudioOptions{Format: "wav"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(song.Audio) != len(file) || !bytes.Equal(song.Audio[44:], file[44:]) {
		t.Fatalf("the slices were not joined in order: %d bytes", len(song.Audio))
	}
	if riff := binary.LittleEndian.Uint32(song.Audio[4:8]); int(riff) != len(file)-8 {
		t.Errorf("RIFF size = %d, want %d", riff, len(file)-8)
	}
	if data := binary.LittleEndian.Uint32(song.Audio[40:44]); data != 100 {
		t.Errorf("data size = %d, want 100", data)
	}
	if song.Duration != 197984*time.Millisecond || song.Metered.Cost != 24 || song.Channels != 2 {
		t.Errorf("song = %+v", song.MusicInfo)
	}
	if got := string(fs.Last().Body); got != `{"style":"Slow piano","instrumental":true,"audio":{"format":"wav"}}` {
		t.Errorf("body = %s", got)
	}
}

func TestSpeak(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/tts", fakeserver.JSON(200, `{"success": true, "voice": "athena", "format": "mp3", "audio_base64": "`+b64([]byte("ID3audio"))+`",
		"characters": 53, "service_tier": "premium",
		"metered": {"cost": 1, "cost_microcredits": 508800, "rate_card": "flat", "included_used": 0, "included_limit": 0, "purchased": 0, "pool": 19991}}`))
	sp, err := c.Account("a").Speak(context.Background(), plexon.SpeechRequest{Text: "Your order has shipped.", Speed: 1.25})
	if err != nil {
		t.Fatal(err)
	}
	if string(sp.Audio) != "ID3audio" || sp.Voice != "athena" || sp.Characters != 53 || sp.Metered.CostMicrocredits != 508800 {
		t.Errorf("speech = %+v", sp)
	}
	if got := string(fs.Last().Body); got != `{"text":"Your order has shipped.","speed":1.25}` {
		t.Errorf("body = %s", got)
	}
}

func TestSpeakStreamKeepsPCMSamplesWhole(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("POST /api/v1/tts", fakeserver.Stream(
		`data:{"type":"tts_start","voice":"athena","format":"pcm","sample_rate":32000,"channels":1}`,
		`data:{"type":"tts_audio","seq":1,"audio_base64":"`+b64([]byte{1, 2, 3})+`"}`,
		`data:{"type":"tts_audio","seq":2,"audio_base64":"`+b64([]byte{4})+`"}`,
		`data:{"type":"tts_audio","seq":3,"audio_base64":"`+b64([]byte{5, 6, 7})+`"}`,
		`data:{"type":"tts_audio","seq":4,"audio_base64":"`+b64([]byte{8})+`"}`,
		`data:{"type":"tts_usage","characters":9,"metered":{"cost":1,"cost_microcredits":508800,"rate_card":"flat","purchased":0}}`,
		`data:[DONE]`,
	))
	s, err := c.Account("a").SpeakStream(context.Background(), plexon.SpeechRequest{Text: "Read this", Format: "pcm"})
	if err != nil {
		t.Fatal(err)
	}
	var all []byte
	var usage *plexon.SpeechUsage
	for ev, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Audio != nil {
			if len(ev.Audio.Data)%2 != 0 {
				t.Errorf("slice %d holds half a sample: %v", ev.Audio.Seq, ev.Audio.Data)
			}
			all = append(all, ev.Audio.Data...)
		}
		if ev.Usage != nil {
			usage = ev.Usage
		}
	}
	if !bytes.Equal(all, []byte{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Errorf("audio = %v", all)
	}
	if usage == nil || usage.Characters != 9 {
		t.Errorf("usage = %+v", usage)
	}
	if body := fs.Last().JSON(t); body["stream"] != true || body["format"] != "pcm" {
		t.Errorf("body = %v", body)
	}
}

func TestVoicesAndBalance(t *testing.T) {
	c, fs := newClient(t, companyKey)
	fs.On("GET /api/v1/tts/voices", fakeserver.JSON(200, `{"voices": [
		{"id": "athena", "name": "Athena", "gender": "female", "style": "Warm and wise", "default": true},
		{"id": "mine", "name": "My voice", "cloned": true}]}`))
	fs.On("GET /api/v1/balance",
		fakeserver.JSON(200, `{"plan": "payg", "purchased": {"credits": -2, "usd": -0.02, "uc": -2000000},
			"pool": {"credits": 19996, "usd": 199.96, "uc": 19996127520}, "available": {"credits": 19996, "usd": 199.96, "uc": 19996127520},
			"hd_voice": true, "unmetered": true}`, "X-Plexon-Marketplaces: "),
		fakeserver.Error(404, "account_not_found", "Nobody has used this handle."))
	acct := c.Account("cust-4821")

	voices, err := acct.Voices(context.Background())
	if err != nil || len(voices) != 2 || !voices[0].Default || !voices[1].Cloned {
		t.Fatalf("voices = %+v err = %v", voices, err)
	}
	if fs.Last().Header.Get("X-Plexon-Handle") != "cust-4821" {
		t.Error("a GET went without the handle")
	}
	bal, err := acct.Balance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if bal.Plan != "payg" || bal.Purchased.Credits != -2 || bal.Pool.Microcredits != 19996127520 || bal.Available.USD != 199.96 {
		t.Errorf("balance = %+v", bal)
	}
	if bal.Marketplaces == nil || len(bal.Marketplaces) != 0 {
		t.Errorf("an empty header must read as an empty list, got %#v", bal.Marketplaces)
	}
	if _, err := acct.Balance(context.Background()); !errors.Is(err, plexon.ErrAccountNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestTranscribeSendsAForm(t *testing.T) {
	c, fs := newClient(t, companyKey)
	var gotFile, gotName, gotLang string
	fs.On("POST /api/v1/transcribe", func(w http.ResponseWriter, r *http.Request) {
		// The fake has already read the body: parse it from the record.
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"success": true, "text": "Your order has shipped.", "duration_seconds": 4.8, "language": "en",
			"metered": {"cost": 0, "cost_microcredits": 81440, "rate_card": "flat", "included_used": 0, "included_limit": 0, "purchased": 0, "pool": 19441}}`)
	})
	tr, err := c.Account("a").Transcribe(context.Background(), plexon.TranscribeRequest{File: strings.NewReader("RIFFaudio"), Filename: "/tmp/order.mp3", Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if tr.Text != "Your order has shipped." || tr.Duration != 4800*time.Millisecond || tr.Metered.CostMicrocredits != 81440 {
		t.Errorf("transcript = %+v", tr)
	}
	req := fs.Last()
	_, params, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(bytes.NewReader(req.Body), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	if fh := form.File["file"]; len(fh) == 1 {
		f, _ := fh[0].Open()
		b, _ := io.ReadAll(f)
		gotFile, gotName = string(b), fh[0].Filename
	}
	if v := form.Value["language"]; len(v) == 1 {
		gotLang = v[0]
	}
	if gotFile != "RIFFaudio" || gotName != "order.mp3" || gotLang != "en" {
		t.Errorf("form: file %q name %q language %q", gotFile, gotName, gotLang)
	}
	if _, err := c.Account("a").Transcribe(context.Background(), plexon.TranscribeRequest{File: strings.NewReader("x"), Filename: "order"}); err == nil {
		t.Error("a filename with no extension was sent")
	}
}
