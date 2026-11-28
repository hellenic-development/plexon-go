package plexon

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
)

// DataURI answers data as a data URI of the given type, such as
// "image/jpeg". Pictures in a chat message and the references of a picture
// or a clip take this form.
func DataURI(mimeType string, data []byte) string {
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// Download copies a finished picture or clip from its temporary link to w.
// The link is on a host outside Plexon and takes no key, so this sends none.
func Download(ctx context.Context, url string, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, fmt.Errorf("plexon: download: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("plexon: download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("plexon: download: the link answered %s", resp.Status)
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return n, fmt.Errorf("plexon: download: %w", err)
	}
	return n, nil
}
