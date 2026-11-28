package plexon

import (
	"context"
	"encoding/json"
	"time"
)

// ImageRequest asks for one picture.
type ImageRequest struct {
	// Prompt describes the picture, 1 to 32,000 characters.
	Prompt string `json:"prompt"`
	// AspectRatio is one of 1:1, 16:9, 9:16, 4:3, 3:4, 3:2, 2:3, 21:9.
	// Empty leaves the choice to the model.
	AspectRatio string `json:"aspect_ratio,omitempty"`
	// Resolution is "1K" (the default) or "2K".
	Resolution string `json:"resolution,omitempty"`
	// ReferenceImages are up to 6 data URIs ([DataURI]) of JPEG, PNG or
	// WebP pictures, 10 MB each and 40 MB together. A link is refused.
	ReferenceImages []string `json:"reference_images,omitempty"`
}

// Image is a finished picture.
type Image struct {
	// URL is a temporary link on a host outside Plexon. Download the
	// picture at once ([Download]).
	URL           string `json:"url"`
	RevisedPrompt string `json:"revised_prompt"`
	// Size is the picture's size in pixels, such as "880x1184".
	Size string `json:"size"`
	// Notice is a sentence to pass on when the picture is not quite what
	// was asked for, or empty.
	Notice  string   `json:"notice"`
	Metered *Metered `json:"metered"`

	Marketplaces []string `json:"-"`
}

// ImageStart is the first event of a picture.
type ImageStart struct {
	Resolution  string `json:"resolution"`
	AspectRatio string `json:"aspect_ratio"`
	References  int    `json:"references"`
}

// ImageEvent is one event of a picture: Start first, then Done.
type ImageEvent struct {
	Start *ImageStart
	Done  *Image
}

// ImageStream starts a picture and answers its events.
func (a *Account) ImageStream(ctx context.Context, req ImageRequest) (*Stream[ImageEvent], error) {
	s, _, err := openStream(ctx, a, "/api/v1/image", req, func(typ string, data []byte) (ImageEvent, bool, error) {
		switch typ {
		case "image_start":
			var v ImageStart
			err := json.Unmarshal(data, &v)
			return ImageEvent{Start: &v}, true, err
		case "image_done":
			var v Image
			err := json.Unmarshal(data, &v)
			return ImageEvent{Done: &v}, true, err
		}
		return ImageEvent{}, false, nil
	})
	return s, err
}

// Image makes a picture and waits for it. A picture is priced before it
// starts, and the call is never retried: an error after the stream opened may
// still have been charged.
func (a *Account) Image(ctx context.Context, req ImageRequest) (*Image, error) {
	s, err := a.ImageStream(ctx, req)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out *Image
	for s.Next() {
		if d := s.Event().Done; d != nil {
			out = d
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrStreamCut
	}
	out.Marketplaces = s.Marketplaces()
	return out, nil
}

// VideoRequest asks for one clip.
type VideoRequest struct {
	// Prompt describes the clip, up to 7,000 characters. It is required
	// unless FirstFrame is sent.
	Prompt string `json:"prompt,omitempty"`
	// Duration is 4 to 15 seconds. Zero leaves the default of 6.
	Duration int `json:"duration,omitempty"`
	// Resolution is "768P" (the default) or "2K".
	Resolution string `json:"resolution,omitempty"`
	// AspectRatio is one of 21:9, 16:9, 4:3, 1:1, 3:4, 9:16, adaptive.
	AspectRatio string `json:"aspect_ratio,omitempty"`
	// FirstFrame and LastFrame are https links or data URIs, 20 MB each.
	FirstFrame string `json:"first_frame,omitempty"`
	LastFrame  string `json:"last_frame,omitempty"`
	// ReferenceImages are up to 9 links or data URIs.
	ReferenceImages []string `json:"reference_images,omitempty"`
	// ReferenceVideos are up to 3 data URIs of mp4 or quicktime, 15
	// seconds in total. A link is refused.
	ReferenceVideos []string `json:"reference_videos,omitempty"`
	// ReferenceAudio are up to 3 links or data URIs.
	ReferenceAudio []string `json:"reference_audio,omitempty"`
}

// Video is a finished clip.
type Video struct {
	// URL is a temporary link on a host outside Plexon. Download the clip
	// at once ([Download]).
	URL string `json:"url"`
	// CoverURL is a still of the clip, when one was made.
	CoverURL string   `json:"cover_url"`
	Metered  *Metered `json:"metered"`

	Marketplaces []string `json:"-"`
}

// VideoStart is the first event of a clip.
type VideoStart struct {
	Duration    int    `json:"duration"`
	Resolution  string `json:"resolution"`
	AspectRatio string `json:"aspect_ratio"`
	// OnCredits is set when the clip is paid from credits.
	OnCredits bool `json:"on_credits"`
}

// VideoProgress arrives about every 10 seconds while a clip is made.
type VideoProgress struct {
	// Status is "Queued", then "Processing".
	Status  string
	Elapsed time.Duration
}

// VideoEvent is one event of a clip: Start, some Progress, then Done.
type VideoEvent struct {
	Start    *VideoStart
	Progress *VideoProgress
	Done     *Video
}

// VideoStream starts a clip and answers its events.
func (a *Account) VideoStream(ctx context.Context, req VideoRequest) (*Stream[VideoEvent], error) {
	s, _, err := openStream(ctx, a, "/api/v1/video", req, func(typ string, data []byte) (VideoEvent, bool, error) {
		switch typ {
		case "video_start":
			var v VideoStart
			err := json.Unmarshal(data, &v)
			return VideoEvent{Start: &v}, true, err
		case "video_progress":
			var v struct {
				Status    string `json:"status"`
				ElapsedMS int64  `json:"elapsed_ms"`
			}
			err := json.Unmarshal(data, &v)
			return VideoEvent{Progress: &VideoProgress{Status: v.Status, Elapsed: time.Duration(v.ElapsedMS) * time.Millisecond}}, true, err
		case "video_done":
			var v Video
			err := json.Unmarshal(data, &v)
			return VideoEvent{Done: &v}, true, err
		}
		return VideoEvent{}, false, nil
	})
	return s, err
}

// Video makes a clip and waits for it, which takes minutes. Bound the wait
// with the context, never with an HTTP client timeout. A clip is priced
// before it starts and is finished and charged even if you stop waiting.
func (a *Account) Video(ctx context.Context, req VideoRequest) (*Video, error) {
	s, err := a.VideoStream(ctx, req)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out *Video
	for s.Next() {
		if d := s.Event().Done; d != nil {
			out = d
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrStreamCut
	}
	out.Marketplaces = s.Marketplaces()
	return out, nil
}
