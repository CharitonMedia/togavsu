package doctender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// Pictures and videos. Google makes both through one address, with a Gemini API key:
// Nano Banana for pictures and Gemini Omni Flash for videos. A Google sign-in doesn't
// include them.

// The two things that a model can make.
const (
	MakePicture = "picture"
	MakeVideo   = "video"
)

// Making asks a model for one picture or one video.
type Making struct {
	Kind string
	Text string
	// Shape is the width to the height, such as 16:9.
	Shape string
	// Seconds is a video's length.
	Seconds int
	// From is the picture or video to change, or the picture that a video starts from.
	From *Part
}

const (
	geminiHost  = "generativelanguage.googleapis.com"
	geminiOwn   = "https://" + geminiHost + "/v1beta/"
	googleForms = "/v1beta/openai" // where Google takes OpenAI's form, and the key as a bearer
	// googleRevision fixes the form of what Google's address takes and answers.
	googleRevision = "2026-05-20"
)

// googleOwn reports whether an address is Google's own form, which takes the key in a
// header of its own.
func googleOwn(u *url.URL) bool {
	return u.Host == geminiHost && !strings.HasPrefix(u.Path, googleForms)
}

// makes says what a Gemini model makes; empty for every other model.
func makes(id string) string {
	switch {
	case strings.HasPrefix(id, "gemini-omni-"):
		return MakeVideo
	case strings.Contains(id, "nano-banana"), strings.HasPrefix(id, "gemini-") && strings.Contains(id, "-image"):
		return MakePicture
	}
	return ""
}

// withMakers marks the models that make pictures or videos, and adds the ones that Google
// leaves out of its OpenAI-style list.
func withMakers(ctx context.Context, client *http.Client, base string, list inference.Listing) inference.Listing {
	list.Picture, list.Video = map[string]bool{}, map[string]bool{}
	if base != geminiBase {
		return list
	}
	for _, m := range googleModels(ctx, client) {
		id := strings.TrimPrefix(m.Name, "models/")
		if makes(id) == "" || !inference.ValidModelID(id) {
			continue
		}
		if !slices.Contains(list.IDs, id) {
			list.IDs = append(list.IDs, id)
		}
		if list.Names == nil {
			list.Names = map[string]string{}
		}
		if list.Names[id] == "" || list.Names[id] == id {
			list.Names[id] = m.DisplayName
		}
	}
	for _, id := range list.IDs {
		switch makes(id) {
		case MakePicture:
			list.Picture[id] = true
		case MakeVideo:
			list.Video[id] = true
		}
	}
	return list
}

type googleModel struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// googleModels reads Google's own model list. Without it the OpenAI-style list still counts.
func googleModels(ctx context.Context, client *http.Client) []googleModel {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, geminiOwn+"models?pageSize=1000", nil)
	if err != nil {
		return nil
	}
	var out struct {
		Models []googleModel `json:"models"`
	}
	if err := (&Router{HTTP: client}).do(req, &out); err != nil {
		return nil
	}
	return out.Models
}

type googleContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Data     []byte `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
}

type googleTokens struct {
	Modality string `json:"modality"`
	Tokens   int    `json:"tokens"`
}

type googleMade struct {
	Status string `json:"status"`
	Steps  []struct {
		Type    string          `json:"type"`
		Content []googleContent `json:"content"`
	} `json:"steps"`
	Usage struct {
		Input   int            `json:"total_input_tokens"`
		Output  int            `json:"total_output_tokens"`
		Thought int            `json:"total_thought_tokens"`
		By      []googleTokens `json:"output_tokens_by_modality"`
	} `json:"usage"`
}

// make asks Google for one picture or video and waits for it. Google is told to keep
// nothing: the request isn't stored, and a video's copy there is deleted once it is here.
func (r *Router) make(ctx context.Context, model string, m Making) (Response, error) {
	price, priced := domain.MakePriceOf(model)
	kind, format := "image", map[string]any{"mime_type": "image/jpeg", "aspect_ratio": m.Shape}
	if priced {
		format["image_size"] = price.Size
	}
	body := map[string]any{"model": model, "store": false}
	if m.Kind == MakeVideo {
		kind = "video"
		task := "text_to_video"
		format = map[string]any{"delivery": "uri", "resolution": "720p"}
		if m.From != nil && strings.HasPrefix(m.From.MediaType, "video/") {
			task = "edit" // it keeps its own length and shape
		} else {
			format["aspect_ratio"], format["duration"] = m.Shape, fmt.Sprintf("%ds", m.Seconds)
			if m.From != nil {
				task = "image_to_video"
			}
		}
		body["generation_config"] = map[string]any{"video_config": map[string]any{"task": task}}
	}
	format["type"] = kind
	input := []googleContent{}
	if m.From != nil {
		of, _, _ := strings.Cut(m.From.MediaType, "/")
		input = append(input, googleContent{Type: of, MimeType: m.From.MediaType, Data: m.From.Data})
	}
	body["input"], body["response_format"] = append(input, googleContent{Type: "text", Text: m.Text}), format

	var out googleMade
	if err := r.google(ctx, http.MethodPost, "interactions", body, &out); err != nil {
		return Response{}, err
	}
	var got googleContent
	for _, step := range out.Steps {
		for _, c := range step.Content {
			if step.Type == "model_output" && c.Type == kind && (len(c.Data) > zero || c.URI != "") {
				got = c
			}
		}
	}
	if got.URI != "" && len(got.Data) == zero {
		var err error
		if got.Data, err = r.googleFile(ctx, got.URI); err != nil {
			return Response{}, err
		}
	}
	if len(got.Data) == zero {
		// An answer without what was asked for is how a refusal looks.
		return Response{}, inference.ErrDeclined
	}
	made := madePart(m.Kind, got.Data)
	if made.MediaType == "" {
		return Response{}, errors.New("the provider sent something that is not a " + m.Kind)
	}
	resp := Response{Made: made, PromptTokens: out.Usage.Input, CompletionTokens: out.Usage.Output + out.Usage.Thought}
	if priced && out.Usage.Output > zero {
		media := out.Usage.Output
		if len(out.Usage.By) > zero {
			media = zero
			for _, by := range out.Usage.By {
				if strings.EqualFold(by.Modality, kind) {
					media += by.Tokens
				}
			}
		}
		cents := (float64(out.Usage.Input)*price.Input + float64(media)*price.Media + float64(resp.CompletionTokens-media)*price.Text) / 1e6
		resp.CostCents = &cents
	}
	return resp, nil
}

// madePart says what the bytes are by looking at them, never by what the provider calls them.
func madePart(kind string, data []byte) Part {
	media := http.DetectContentType(data)
	// Go knows an MP4 file by its brand, and there are more brands than it knows.
	// Each one starts with a size, four bytes long, and this mark.
	if bytes.Index(data, []byte("ftyp")) == len("size") {
		media = "video/mp4"
	}
	if kind == MakeVideo && media == "video/mp4" || kind == MakePicture && slices.Contains([]string{"image/jpeg", "image/png", "image/webp"}, media) {
		return Part{MediaType: media, Data: data}
	}
	return Part{}
}

var googleFileID = regexp.MustCompile(`(?:^|/)files/([a-z0-9-]+)(?:[:?]|$)`)

// googleFile waits until a video is ready at Google, fetches it and deletes it there. Only
// the file's ID is taken from the answer, never its address.
func (r *Router) googleFile(ctx context.Context, uri string) ([]byte, error) {
	found := googleFileID.FindStringSubmatch(uri)
	if found == nil {
		return nil, errors.New("the provider named no file")
	}
	file := "files/" + found[one]
	defer func() {
		late, stop := context.WithTimeout(context.WithoutCancel(ctx), domain.MakeCleanUp)
		defer stop()
		_ = r.google(late, http.MethodDelete, file, nil, &struct{}{})
	}()
	for {
		var at struct {
			State string `json:"state"`
		}
		if err := r.google(ctx, http.MethodGet, file, nil, &at); err != nil {
			return nil, err
		}
		if at.State == "ACTIVE" {
			break
		}
		if at.State == "FAILED" {
			return nil, inference.ErrDeclined
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(domain.MakePoll):
		}
	}
	return r.googleBytes(ctx, geminiOwn+file+":download?alt=media")
}

// googleBytes downloads a file. Google may send the request on to another path of the same
// host, and only there does it follow.
func (r *Router) googleBytes(ctx context.Context, at string) ([]byte, error) {
	for range domain.MakeRedirects {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
		if err != nil {
			return nil, err
		}
		resp, err := r.client().Do(req)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, domain.MakeReplyMaxBytes))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK {
			return raw, nil
		}
		next, err := resp.Location()
		if err != nil || next.Scheme != "https" || next.Host != geminiHost {
			return nil, errors.New("the provider did not send the file: " + resp.Status)
		}
		at = next.String()
	}
	return nil, errors.New("the provider sent the download in a circle")
}

// google sends one request to Google's own address and says in plain terms why it failed.
func (r *Router) google(ctx context.Context, method, path string, body, out any) error {
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		sent = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, geminiOwn+path, sent)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Api-Revision", googleRevision)
	err = r.do(req, out)
	if err == nil {
		return nil
	}
	why := strings.ToLower(err.Error())
	says := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(why, w) })
	}
	switch {
	case strings.HasPrefix(why, "429 "), strings.HasPrefix(why, "402 "):
		return errors.Join(err, inference.ErrNoCredit)
	case strings.HasPrefix(why, "400 ") && says("api_key_invalid", "api key not valid"):
		return errors.Join(err, ErrKeyRefused)
	case strings.HasPrefix(why, "400 ") && says("safety", "blocked", "prohibited", "policy", "policies"):
		return errors.Join(err, inference.ErrDeclined)
	}
	return err
}
