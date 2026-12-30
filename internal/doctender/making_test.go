package doctender

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

const (
	testPNG = "\x89PNG\r\n\x1a\n rest of a picture"
	testMP4 = "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom rest of a video"
)

func madeAnswer(kind, data string, tokens string) string {
	return `{"status":"completed","steps":[{"type":"thought"},{"type":"model_output","content":[{"type":"text","text":"Here"},{"type":"` + kind + `",` + data + `}]}],"usage":` + tokens + `}`
}

func TestGoogleMakesAPicture(t *testing.T) {
	var sent map[string]any
	r := &Router{HTTP: &http.Client{Transport: wireFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != geminiOwn+"interactions" || req.Header.Get("Api-Revision") != googleRevision {
			t.Errorf("asked %s %s %q", req.Method, req.URL, req.Header.Get("Api-Revision"))
		}
		sent = nil
		_ = json.NewDecoder(req.Body).Decode(&sent)
		return answers(200, madeAnswer("image", `"mime_type":"image/jpeg","data":"`+base64.StdEncoding.EncodeToString([]byte(testPNG))+`"`,
			`{"total_input_tokens":100,"total_output_tokens":1700,"total_thought_tokens":200,"output_tokens_by_modality":[{"modality":"image","tokens":1680},{"modality":"text","tokens":20}]}`)), nil
	})}}
	got, err := r.make(t.Context(), "gemini-nano-banana-3", Making{Kind: MakePicture, Text: "a courthouse", Shape: "4:3"})
	// The bytes say what the picture is, not the provider.
	if err != nil || got.Made.MediaType != "image/png" || string(got.Made.Data) != testPNG || got.PromptTokens != 100 || got.CompletionTokens != 1900 {
		t.Fatalf("%+v %v", got, err)
	}
	if want := (100*150.0 + 1680*3000 + 220*750) / 1e6; got.CostCents == nil || *got.CostCents != want {
		t.Errorf("cost %v, want %v", got.CostCents, want)
	}
	format := sent["response_format"].(map[string]any)
	if sent["store"] != false || sent["model"] != "gemini-nano-banana-3" || format["type"] != "image" || format["aspect_ratio"] != "4:3" || format["image_size"] != "2K" {
		t.Errorf("sent %v", sent)
	}
	if _, err := r.make(t.Context(), "gemini-nano-banana-3", Making{Kind: MakePicture, Text: "at night", Shape: "4:3", From: &Part{MediaType: "image/png", Data: []byte(testPNG)}}); err != nil {
		t.Fatal(err)
	}
	input := sent["input"].([]any)
	if first := input[0].(map[string]any); len(input) != 2 || first["type"] != "image" || first["data"] != base64.StdEncoding.EncodeToString([]byte(testPNG)) || input[1].(map[string]any)["text"] != "at night" {
		t.Errorf("sent %v", input)
	}
	// A model without a known price still works; its cost is unknown, not zero.
	if got, err := r.make(t.Context(), "gemini-nano-banana-9", Making{Kind: MakePicture, Text: "x", Shape: "1:1"}); err != nil || got.CostCents != nil {
		t.Errorf("%+v %v", got.CostCents, err)
	}
}

func TestGoogleMakesAVideo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sent map[string]any
		asks, looks, deleted := []string{}, 0, false
		r := &Router{HTTP: &http.Client{Transport: wireFunc(func(req *http.Request) (*http.Response, error) {
			asks = append(asks, req.Method+" "+req.URL.String())
			switch {
			case strings.HasSuffix(req.URL.Path, "/interactions"):
				sent = nil
				_ = json.NewDecoder(req.Body).Decode(&sent)
				return answers(200, madeAnswer("video", `"uri":"https://elsewhere.example/v1beta/files/abc-1:download?alt=media"`,
					`{"total_input_tokens":0,"total_output_tokens":46336,"output_tokens_by_modality":[{"modality":"video","tokens":46336}]}`)), nil
			case req.Method == http.MethodDelete:
				deleted = true
				return answers(200, `{}`), nil
			case strings.HasSuffix(req.URL.Path, ":download"):
				moved := answers(302, "")
				moved.Header.Set("Location", "https://"+geminiHost+"/download/v1beta/files/abc-1")
				moved.Request = req
				return moved, nil
			case strings.HasPrefix(req.URL.Path, "/download/"):
				return answers(200, testMP4), nil
			}
			looks++
			return answers(200, `{"state":"`+map[bool]string{true: "PROCESSING", false: "ACTIVE"}[looks < 3]+`"}`), nil
		})}}
		got, err := r.make(t.Context(), "gemini-omni-1.2-flash", Making{Kind: MakeVideo, Text: "rain", Shape: "9:16", Seconds: 8})
		if err != nil || got.Made.MediaType != "video/mp4" || string(got.Made.Data) != testMP4 || looks != 3 || !deleted {
			t.Fatalf("%q %v, %d looks, deleted %v, %v", got.Made.MediaType, err, looks, deleted, asks)
		}
		if got.CostCents == nil || *got.CostCents < 55 || *got.CostCents > 56 {
			t.Errorf("8 seconds cost %v", got.CostCents)
		}
		for _, ask := range asks {
			if !strings.Contains(ask, "https://"+geminiHost+"/") {
				t.Errorf("went to %s", ask)
			}
		}
		format, task := sent["response_format"].(map[string]any), func() any {
			return sent["generation_config"].(map[string]any)["video_config"].(map[string]any)["task"]
		}
		if format["duration"] != "8s" || format["aspect_ratio"] != "9:16" || format["resolution"] != "720p" || task() != "text_to_video" || sent["store"] != false {
			t.Errorf("sent %v", sent)
		}
		for media, want := range map[string]string{"image/png": "image_to_video", "video/mp4": "edit"} {
			if _, err := r.make(t.Context(), "gemini-omni-1.2-flash", Making{Kind: MakeVideo, Text: "x", Shape: "16:9", Seconds: 8, From: &Part{MediaType: media, Data: []byte("x")}}); err != nil || task() != want {
				t.Errorf("from %s: %v %v", media, task(), err)
			}
			_, timed := sent["response_format"].(map[string]any)["duration"]
			if timed == (want == "edit") {
				t.Errorf("%s: sent a length: %v", want, timed)
			}
		}
	})
}

func TestGoogleSaysWhyItMadeNothing(t *testing.T) {
	ask := func(status int, body string) error {
		r := &Router{HTTP: &http.Client{Transport: wireFunc(func(*http.Request) (*http.Response, error) { return answers(status, body), nil })}}
		_, err := r.make(t.Context(), "gemini-nano-banana-3", Making{Kind: MakePicture, Text: "x", Shape: "1:1"})
		return err
	}
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"no billing":       {429, `{"error":{"message":"You exceeded your current quota"}}`, inference.ErrNoCredit},
		"a wrong key":      {400, `{"error":{"message":"API key not valid. Please pass a valid API key."}}`, ErrKeyRefused},
		"a filter":         {400, `{"error":{"message":"The request was blocked by safety settings"}}`, inference.ErrDeclined},
		"words, no image":  {200, `{"status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"I can't"}]}]}`, inference.ErrDeclined},
		"nothing whatever": {200, `{}`, inference.ErrDeclined},
	} {
		if err := ask(tc.status, tc.body); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := ask(500, `{}`); err == nil || errors.Is(err, inference.ErrDeclined) || errors.Is(err, inference.ErrNoCredit) {
		t.Errorf("a server error: %v", err)
	}
	// A page of HTML, or anything else that isn't a picture, is never kept as one.
	if err := ask(200, madeAnswer("image", `"mime_type":"image/png","data":"`+base64.StdEncoding.EncodeToString([]byte("<html><script>"))+`"`, `{}`)); err == nil {
		t.Error("kept a page as a picture")
	}
}

func TestOnlyAGeminiKeyMakesThings(t *testing.T) {
	client := &http.Client{Transport: wireFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/v1beta/models" {
			t.Errorf("asked %s", req.URL)
		}
		return answers(200, `{"models":[{"name":"models/gemini-omni-1.2-flash","displayName":"Gemini Omni Flash 1.2"},{"name":"models/gemini-nano-banana-3","displayName":"Nano Banana 3"},{"name":"models/gemini-3.5-pro"}]}`), nil
	})}
	list := inference.Listing{IDs: []string{"gemini-3.5-pro", "gemini-2.5-flash-image"}}
	got := withMakers(t.Context(), client, geminiBase, list)
	if pictures := slices.Sorted(maps.Keys(got.Picture)); !slices.Equal(pictures, []string{"gemini-2.5-flash-image", "gemini-nano-banana-3"}) {
		t.Errorf("pictures: %v", pictures)
	}
	if !got.Video["gemini-omni-1.2-flash"] || len(got.Video) != 1 || got.Names["gemini-nano-banana-3"] != "Nano Banana 3" || len(got.IDs) != 4 {
		t.Errorf("%+v", got)
	}
	if other := withMakers(t.Context(), client, openRouterBase, inference.Listing{IDs: []string{"google/gemini-nano-banana-3"}}); len(other.Picture)+len(other.Video) != 0 {
		t.Errorf("a broker: %+v", other)
	}
	// Nothing is sent when the connection isn't Google's own.
	d := inference.Dispatch{Connection: inference.Connection{ID: "x", Revision: 1, Provider: inference.Compatible, BaseURL: openRouterBase, Enabled: true}, Model: "m", Operation: inference.Chat, Class: inference.General}
	if _, facts, err := (PasuTransport{}).Call(t.Context(), d, nil, nil, Request{Make: &Making{Kind: MakePicture}}); err == nil || facts.WireState != "not_sent" {
		t.Errorf("%v %+v", err, facts)
	}
}

func TestMadePartLooksAtTheBytes(t *testing.T) {
	for data, want := range map[string]string{testMP4: "video/mp4", "\x00\x00\x00\x18ftypiso5\x00\x00\x02\x00iso5iso6avc1": "video/mp4", testPNG: "", "<html>": "", "": ""} {
		if got := madePart(MakeVideo, []byte(data)).MediaType; got != want {
			t.Errorf("%q: %q", data, got)
		}
	}
}

func TestMakePrices(t *testing.T) {
	for model, want := range map[string]float64{"gemini-nano-banana-3": 5.04, "gemini-3.1-flash-image": 10.08, "gemini-3-pro-image": 13.44, "gemini-omni-1.2-flash": 6.95} {
		if p, ok := domain.MakePriceOf(model); !ok || p.Cents() < want-.01 || p.Cents() > want+.01 {
			t.Errorf("%s: %v cents, want %v", model, p.Cents(), want)
		}
	}
}
