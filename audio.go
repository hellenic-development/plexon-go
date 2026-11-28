package plexon

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"time"
)

// AudioOptions is the format of a song.
type AudioOptions struct {
	// Format is "mp3" (the default) or "wav".
	Format string `json:"format,omitempty"`
	// SampleRate is 16000, 24000, 32000 or 44100 (the default).
	SampleRate int `json:"sample_rate,omitempty"`
	// Bitrate is 32000, 64000, 128000 or 256000 (the default).
	Bitrate int `json:"bitrate,omitempty"`
}

// MusicRequest asks for one song. At least one of Style and Lyrics is needed.
type MusicRequest struct {
	// Style describes the music, up to 2,000 characters.
	Style string `json:"style,omitempty"`
	// Lyrics are up to 3,500 characters, with [verse], [chorus] and
	// [bridge] tags.
	Lyrics string `json:"lyrics,omitempty"`
	// Instrumental needs Style and cannot go with a reference.
	Instrumental bool `json:"instrumental,omitempty"`
	// ReferenceURL is an https link to a recording to cover.
	ReferenceURL string `json:"reference_url,omitempty"`
	// ReferenceBase64 is a recording as plain base64, not a data URI, up
	// to 20 MB.
	ReferenceBase64 string `json:"reference_base64,omitempty"`
	// UseMyVoice sings with the account's cloned voice. It needs Lyrics.
	UseMyVoice bool          `json:"use_my_voice,omitempty"`
	Audio      *AudioOptions `json:"audio,omitempty"`
}

// MusicInfo describes a finished song.
type MusicInfo struct {
	Format     string        `json:"format"`
	Duration   time.Duration `json:"-"`
	SampleRate int           `json:"sample_rate"`
	Bitrate    int           `json:"bitrate"`
	Channels   int           `json:"channels"`
	SizeBytes  int           `json:"size_bytes"`
	Metered    *Metered      `json:"metered"`
}

// Song is a finished song with its audio.
type Song struct {
	MusicInfo
	// Audio is the whole file. A wav's header already holds the real
	// sizes.
	Audio []byte

	Marketplaces []string
}

// AudioSlice is one piece of a streamed recording. Slices are numbered from
// 1 and are joined in that order.
type AudioSlice struct {
	Seq  int
	Data []byte
}

// MusicStart is the first event of a song.
type MusicStart struct {
	Format string `json:"format"`
	// Cover is set when the song covers a reference.
	Cover bool `json:"cover"`
}

// MusicEvent is one event of a song: Start, the Audio slices, then Done.
type MusicEvent struct {
	Start *MusicStart
	Audio *AudioSlice
	Done  *MusicInfo
}

type audioFrame struct {
	Seq         int    `json:"seq"`
	AudioBase64 string `json:"audio_base64"`
}

func (f audioFrame) slice() (*AudioSlice, error) {
	b, err := base64.StdEncoding.DecodeString(f.AudioBase64)
	if err != nil {
		return nil, fmt.Errorf("audio slice %d: %w", f.Seq, err)
	}
	return &AudioSlice{Seq: f.Seq, Data: b}, nil
}

// MusicStream starts a song and answers its events. The audio of a streamed
// wav carries placeholder sizes in its header: [Account.Music] fixes them,
// and so does [FixWAVHeader] on the joined file.
func (a *Account) MusicStream(ctx context.Context, req MusicRequest) (*Stream[MusicEvent], error) {
	s, _, err := openStream(ctx, a, "/api/v1/music", req, func(typ string, data []byte) (MusicEvent, bool, error) {
		switch typ {
		case "music_start":
			var v MusicStart
			err := json.Unmarshal(data, &v)
			return MusicEvent{Start: &v}, true, err
		case "music_audio":
			var f audioFrame
			if err := json.Unmarshal(data, &f); err != nil {
				return MusicEvent{}, false, err
			}
			sl, err := f.slice()
			return MusicEvent{Audio: sl}, true, err
		case "music_done":
			var v struct {
				MusicInfo
				DurationMS int64 `json:"duration_ms"`
			}
			err := json.Unmarshal(data, &v)
			v.Duration = time.Duration(v.DurationMS) * time.Millisecond
			return MusicEvent{Done: &v.MusicInfo}, true, err
		}
		return MusicEvent{}, false, nil
	})
	return s, err
}

// Music makes a song and waits for it, which takes about as long as the song
// plays. A song is priced before it starts and is never retried.
func (a *Account) Music(ctx context.Context, req MusicRequest) (*Song, error) {
	s, err := a.MusicStream(ctx, req)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var parts []AudioSlice
	var info *MusicInfo
	for s.Next() {
		ev := s.Event()
		if ev.Audio != nil {
			parts = append(parts, *ev.Audio)
		}
		if ev.Done != nil {
			info = ev.Done
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if info == nil {
		return nil, ErrStreamCut
	}
	song := &Song{MusicInfo: *info, Audio: joinSlices(parts), Marketplaces: s.Marketplaces()}
	if info.Format == "wav" {
		FixWAVHeader(song.Audio)
	}
	return song, nil
}

// joinSlices joins audio slices in the order of their numbers.
func joinSlices(sl []AudioSlice) []byte {
	slices.SortStableFunc(sl, func(a, b AudioSlice) int { return a.Seq - b.Seq })
	n := 0
	for _, s := range sl {
		n += len(s.Data)
	}
	out := make([]byte, 0, n)
	for _, s := range sl {
		out = append(out, s.Data...)
	}
	return out
}

// FixWAVHeader writes the real sizes into the header of a wav that was
// streamed, whose header holds placeholders. It changes b in place and
// answers false when b is not a wav it understands.
func FixWAVHeader(b []byte) bool {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return false
	}
	binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)-8))
	for off := 12; off+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		if string(b[off:off+4]) == "data" {
			binary.LittleEndian.PutUint32(b[off+4:off+8], uint32(len(b)-off-8))
			return true
		}
		if size < 0 || off+8+size > len(b) {
			return false
		}
		off += 8 + size + size%2
	}
	return false
}

// SpeechRequest asks for a text to be read aloud.
type SpeechRequest struct {
	// Text is 1 to 5,000 characters.
	Text string `json:"text"`
	// Voice is an id from [Account.Voices]. Empty is the default voice.
	Voice string `json:"voice,omitempty"`
	// Speed is 0.5 to 2. Zero leaves the default of 1.
	Speed float64 `json:"speed,omitempty"`
	// Pitch is -12 to 12.
	Pitch int `json:"pitch,omitempty"`
	// Emotion is one of happy, sad, angry, fearful, disgusted, surprised,
	// calm, fluent, whisper.
	Emotion string `json:"emotion,omitempty"`
	// Format is "mp3" (the default), "wav", "pcm" or "flac".
	Format string `json:"format,omitempty"`
	// Quality is "standard" (the default) or "hd".
	Quality string `json:"quality,omitempty"`
}

type speechWire struct {
	SpeechRequest
	Stream bool `json:"stream,omitempty"`
}

// Speech is a finished reading.
type Speech struct {
	Voice      string   `json:"voice"`
	Format     string   `json:"format"`
	Characters int      `json:"characters"`
	Metered    *Metered `json:"metered"`
	// Audio is the whole file.
	Audio []byte `json:"-"`

	Marketplaces []string `json:"-"`
}

// Speak reads a text aloud and answers the whole recording.
func (a *Account) Speak(ctx context.Context, req SpeechRequest) (*Speech, error) {
	var out struct {
		Speech
		AudioBase64 string `json:"audio_base64"`
	}
	h, err := a.call(ctx, request{method: http.MethodPost, path: "/api/v1/tts", body: speechWire{SpeechRequest: req}}, &out)
	if err != nil {
		return nil, err
	}
	audio, err := base64.StdEncoding.DecodeString(out.AudioBase64)
	if err != nil {
		return nil, fmt.Errorf("plexon: decode speech audio: %w", err)
	}
	out.Audio, out.Marketplaces = audio, marketplaces(h)
	return &out.Speech, nil
}

// SpeechStart is the first event of a streamed reading.
type SpeechStart struct {
	Voice      string `json:"voice"`
	Format     string `json:"format"`
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
}

// SpeechUsage is the last event of a streamed reading.
type SpeechUsage struct {
	Characters int      `json:"characters"`
	Metered    *Metered `json:"metered"`
}

// SpeechEvent is one event of a streamed reading: Start, the Audio slices,
// then Usage.
type SpeechEvent struct {
	Start *SpeechStart
	Audio *AudioSlice
	Usage *SpeechUsage
}

// SpeakStream reads a text aloud and answers the audio in slices, to play
// while it is made. With the "pcm" format (16-bit signed little-endian mono,
// no header) every slice this stream answers holds whole samples: the server
// may cut one in the middle of a sample, and the odd byte is carried over to
// the next.
func (a *Account) SpeakStream(ctx context.Context, req SpeechRequest) (*Stream[SpeechEvent], error) {
	pcm := req.Format == "pcm"
	var carry []byte
	s, _, err := openStream(ctx, a, "/api/v1/tts", speechWire{SpeechRequest: req, Stream: true}, func(typ string, data []byte) (SpeechEvent, bool, error) {
		switch typ {
		case "tts_start":
			var v SpeechStart
			err := json.Unmarshal(data, &v)
			return SpeechEvent{Start: &v}, true, err
		case "tts_audio":
			var f audioFrame
			if err := json.Unmarshal(data, &f); err != nil {
				return SpeechEvent{}, false, err
			}
			sl, err := f.slice()
			if err != nil {
				return SpeechEvent{}, false, err
			}
			if pcm {
				buf := append(carry, sl.Data...)
				carry = nil
				if len(buf)%2 == 1 {
					carry = []byte{buf[len(buf)-1]}
					buf = buf[:len(buf)-1]
				}
				if len(buf) == 0 {
					return SpeechEvent{}, false, nil
				}
				sl.Data = buf
			}
			return SpeechEvent{Audio: sl}, true, nil
		case "tts_usage":
			var v SpeechUsage
			err := json.Unmarshal(data, &v)
			return SpeechEvent{Usage: &v}, true, err
		}
		return SpeechEvent{}, false, nil
	})
	return s, err
}

// Voice is a voice a reading can use.
type Voice struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Gender string `json:"gender,omitempty"`
	Style  string `json:"style,omitempty"`
	// Default marks the voice used when none is named.
	Default bool `json:"default,omitempty"`
	// Cloned marks the account's own cloned voice.
	Cloned bool `json:"cloned,omitempty"`
}

// Voices lists the voices the account can use. It is free.
func (a *Account) Voices(ctx context.Context) ([]Voice, error) {
	var out struct {
		Voices []Voice `json:"voices"`
	}
	if _, err := a.call(ctx, request{method: http.MethodGet, path: "/api/v1/tts/voices"}, &out); err != nil {
		return nil, err
	}
	return out.Voices, nil
}

// TranscribeRequest is a recording to turn into text.
type TranscribeRequest struct {
	// File is the recording, up to 32 MB and about 8 minutes.
	File io.Reader
	// Filename must end in the recording's extension, because the server
	// reads the type from it: .wav, .mp3, .m4a, .flac, .ogg, .oga, .opus,
	// .aac, .aiff or .aif.
	Filename string
	// Language is an optional hint, such as "en" or "el".
	Language string
}

// Transcript is the text of a recording.
type Transcript struct {
	// Text may be empty: a recording with no speech is not an error.
	Text string `json:"text"`
	// Duration is the measured length the call was charged by.
	Duration time.Duration `json:"-"`
	// Language is the hint that was sent, or empty.
	Language string   `json:"language"`
	Metered  *Metered `json:"metered"`

	Marketplaces []string `json:"-"`
}

// Transcribe turns a recording into text. It is charged after the call, by
// the recording's measured length.
func (a *Account) Transcribe(ctx context.Context, req TranscribeRequest) (*Transcript, error) {
	if req.File == nil {
		return nil, errors.New("plexon: a transcription needs a File")
	}
	if filepath.Ext(req.Filename) == "" {
		return nil, errors.New("plexon: a transcription's Filename needs the recording's extension, such as .mp3")
	}
	up := a.c.hc.NewUploader()
	if err := up.AddFileSource("file", filepath.Base(req.Filename), req.File); err != nil {
		return nil, fmt.Errorf("plexon: read the recording: %w", err)
	}
	if req.Language != "" {
		if err := up.AddField("language", req.Language); err != nil {
			return nil, fmt.Errorf("plexon: %w", err)
		}
	}
	var out struct {
		Transcript
		DurationSeconds float64 `json:"duration_seconds"`
	}
	h, err := a.call(ctx, request{method: http.MethodPost, path: "/api/v1/transcribe", upload: up}, &out)
	if err != nil {
		return nil, err
	}
	out.Duration = time.Duration(out.DurationSeconds * float64(time.Second))
	out.Marketplaces = marketplaces(h)
	return &out.Transcript, nil
}
