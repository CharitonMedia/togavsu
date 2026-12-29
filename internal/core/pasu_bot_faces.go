package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"hash/fnv"
	"image"
	_ "image/jpeg" // the two kinds of picture a face takes
	_ "image/png"
	"net/http"
	"slices"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Every bot has a face: one of the drawings in web/static/pasu-faces.svg in one of the
// colors of pasu-rail.css, or a picture that its owner chose.

var (
	pasuBotShapes = []string{"inkwell", "envelope", "bell", "book", "mug", "seal", "folder", "stamp"}
	pasuBotColors = []string{"teal", "orange", "rose", "blue", "violet", "green", "red", "gold", "slate"}
)

const pasuBotsPictureKeyPrefix = "pasu.private.bots.picture."

func pasuBotPictureKey(id domain.ID) string { return pasuBotsPictureKeyPrefix + string(id) }

// pasuBotFace is kept with the bot. Picture is the fingerprint of the picture, which has a row
// of its own, and is empty while the drawing is the face.
type pasuBotFace struct {
	Shape   string `json:"shape,omitempty"`
	Color   string `json:"color,omitempty"`
	Picture string `json:"picture,omitempty"`
}

type pasuBotFaceView struct {
	Shape   string `json:"shape"`
	Color   string `json:"color"`
	Picture string `json:"picture,omitempty"`
}

// pasuBotFaceOf fills in the face of a bot from before there were any. It follows from the ID,
// so it stays the same.
func pasuBotFaceOf(id domain.ID, f pasuBotFace) pasuBotFaceView {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(id))
	n := int(sum.Sum32())
	v := pasuBotFaceView{Shape: f.Shape, Color: f.Color}
	if v.Shape == "" {
		v.Shape = pasuBotShapes[n%len(pasuBotShapes)]
	}
	if v.Color == "" {
		v.Color = pasuBotColors[n/len(pasuBotShapes)%len(pasuBotColors)]
	}
	if f.Picture != "" {
		v.Picture = "/api/v1/pasu/bots/pictures/" + string(id) + "?v=" + f.Picture
	}
	return v
}

// pasuBotFaceInput is the part of a create or update that dresses the bot. An empty picture
// takes the picture away.
type pasuBotFaceInput struct {
	Face struct {
		Shape string `json:"shape"`
		Color string `json:"color"`
	} `json:"face"`
	Picture string `json:"picture"`
}

// read checks the input and says what goes in the picture's row: nil leaves it alone.
func (in pasuBotFaceInput) read(givenPicture bool) (picture *string, err error) {
	if in.Face.Shape != "" && !slices.Contains(pasuBotShapes, in.Face.Shape) {
		return nil, domain.Invalid("face.shape", "choose one of the drawn faces")
	}
	if in.Face.Color != "" && !slices.Contains(pasuBotColors, in.Face.Color) {
		return nil, domain.Invalid("face.color", "choose one of the colors")
	}
	if !givenPicture {
		return nil, nil
	}
	if in.Picture == "" {
		return &in.Picture, nil
	}
	raw, err := base64.StdEncoding.DecodeString(in.Picture)
	if err != nil || len(raw) > domain.PasuBotPictureMaxBytes {
		return nil, domain.Invalid("picture", "supply a smaller picture")
	}
	size, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, domain.Invalid("picture", "supply a PNG or JPEG picture")
	}
	if size.Width > domain.PasuBotPictureMaxSide || size.Height > domain.PasuBotPictureMaxSide {
		return nil, domain.Invalid("picture", "supply a picture of at most 512 by 512")
	}
	if _, _, err := image.Decode(bytes.NewReader(raw)); err != nil {
		return nil, domain.Invalid("picture", "the picture is damaged")
	}
	return &in.Picture, nil
}

func (in pasuBotFaceInput) dress(id domain.ID, f *pasuBotFace, picture *string) {
	now := pasuBotFaceOf(id, *f)
	f.Shape, f.Color = now.Shape, now.Color
	if in.Face.Shape != "" {
		f.Shape = in.Face.Shape
	}
	if in.Face.Color != "" {
		f.Color = in.Face.Color
	}
	if picture != nil {
		f.Picture = ""
		if *picture != "" {
			f.Picture = pasuChatSHA256(*picture)
		}
	}
}

// putPicture writes or removes a bot's picture in the transaction that changes the bot.
func (s *pasuBotStore) putPicture(ctx context.Context, tx settings.Store, actor, id domain.ID, picture *string) error {
	switch {
	case picture == nil:
		return nil
	case *picture == "":
		return tx.Delete(ctx, pasuBotPictureKey(id))
	}
	return tx.Put(ctx, pasuBotPictureKey(id), *picture, s.now(), actor)
}

func (a *App) pasuBotPicture(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	id := pasuID(r, "bot_id")
	bot, found, err := rows.getBot(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found || !a.pasuBotVisible(p, bot) || bot.Face.Picture == "" {
		writeErr(w, domain.NotFound("picture"))
		return
	}
	held, found, err := rows.rows.Get(r.Context(), pasuBotPictureKey(id))
	if err != nil {
		writeErr(w, err)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(held)
	if !found || err != nil {
		writeErr(w, domain.NotFound("picture"))
		return
	}
	h := w.Header()
	h.Set("Content-Type", http.DetectContentType(raw))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	// The address carries the picture's fingerprint, so what it names never changes.
	h.Set("Cache-Control", "private, max-age=604800, immutable")
	_, _ = w.Write(raw)
}
