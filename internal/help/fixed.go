package help

import (
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// limits are the help records' input-safety bounds and the guide search weights
// (fixed.json). They are not firm settings.
type limits struct {
	TitleMax         int `json:"title_max"`
	ItemBodyMax      int `json:"item_body_max"`
	PageMarkdownMax  int `json:"page_markdown_max"`
	LLMsParagraphMax int `json:"llms_paragraph_max"`
	WeightTitle      int `json:"weight_title"`
	WeightKeyword    int `json:"weight_keyword"`
	WeightBody       int `json:"weight_body"`
	WeightPhrase     int `json:"weight_phrase"`

	// The help desk's search (ask.go): how much a word counts where it stands, the BM25
	// constants, and how much of the guide goes with one question.
	AskHeading    float64 `json:"ask_heading"`
	AskTitle      float64 `json:"ask_title"`
	AskKeyword    float64 `json:"ask_keyword"`
	AskBody       float64 `json:"ask_body"`
	AskAsks       float64 `json:"ask_asks"`
	AskLike       float64 `json:"ask_like"`
	AskK1         float64 `json:"ask_k1"`
	AskB          float64 `json:"ask_b"`
	AskBefore     float64 `json:"ask_before"`
	AskScreen     float64 `json:"ask_screen"`
	AskScreenBase float64 `json:"ask_screen_base"`
	AskThisScreen float64 `json:"ask_this_screen"`
	AskFloor      float64 `json:"ask_floor"`
	AskPassages   int     `json:"ask_passages"`
	AskOthers     int     `json:"ask_others"`
	AskChars      int     `json:"ask_chars"`
	AskSection    int     `json:"ask_section"`
	AskPage       int     `json:"ask_page"`
	AskOpen       int     `json:"ask_open"`
	AskMap        float64 `json:"ask_map"`
	AskRounds     int     `json:"ask_rounds"`
	AskList       int     `json:"ask_list"`
	AskIndexes    int     `json:"ask_indexes"`
	FirmID        int     `json:"firm_id"`
	AskFewWords   int     `json:"ask_few_words"`
	AskFollowUp   int     `json:"ask_follow_up"`
	AskShort      int     `json:"ask_short"`
	AskUnknown    float64 `json:"ask_unknown"`
	AskSure       float64 `json:"ask_sure"`
	StemMin       int     `json:"stem_min"`
	TypoMin       int     `json:"typo_min"`
}

//go:embed fixed.json
var fixedJSON []byte

var fixed = func() limits {
	var l limits
	if err := json.Unmarshal(fixedJSON, &l); err != nil {
		panic(fmt.Sprintf("help: fixed.json: %v", err))
	}
	return l
}()

// registryDefault is a setting's registry default.
func registryDefault(key string) string {
	for _, d := range settings.Definitions() {
		if d.Key == key {
			return d.Default
		}
	}
	return ""
}
