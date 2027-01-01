package movein

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Kind is what the values of a column look like. It is all the AI is ever told about
// them.
type Kind string

const (
	KindBlank  Kind = "empty"
	KindID     Kind = "record number"
	KindEmail  Kind = "email address"
	KindPhone  Kind = "phone number"
	KindDate   Kind = "date"
	KindStamp  Kind = "date and time"
	KindClock  Kind = "time of day"
	KindMoney  Kind = "amount of money"
	KindNumber Kind = "number"
	KindSSN    Kind = "ID number"
	KindEIN    Kind = "business tax number"
	KindState  Kind = "state"
	KindZIP    Kind = "ZIP code"
	KindYesNo  Kind = "yes or no"
	KindPerson Kind = "person's name"
	KindOrg    Kind = "company name"
	KindStreet Kind = "street address"
	KindCase   Kind = "case number"
	KindFile   Kind = "file name"
	KindWord   Kind = "single word"
	KindShort  Kind = "short text"
	KindLong   Kind = "long text"
)

func (k Kind) typed() bool {
	switch k {
	case KindBlank, KindWord, KindShort, KindLong, KindPerson, KindOrg:
		return false
	}
	return true
}

var (
	reEmail  = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[A-Za-z]{2,}$`)
	rePhone  = regexp.MustCompile(`^(\+?1[\s.-]?)?\(?\d{3}\)?[\s.-]?\d{3}[\s.-]?\d{4}(\s*(x|ext\.?)\s*\d+)?$`)
	reSSN    = regexp.MustCompile(`^\d{3}-\d{2}-\d{4}$|^[Xx*]{3}-[Xx*]{2}-\d{4}$`)
	reEIN    = regexp.MustCompile(`^\d{2}-\d{7}$`)
	reZIP    = regexp.MustCompile(`^\d{5}(-\d{4})?$`)
	reInt    = regexp.MustCompile(`^-?\d{1,12}$`)
	reUUID   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reNumber = regexp.MustCompile(`^-?\d{1,12}(\.\d+)?$`)
	reMoney  = regexp.MustCompile(`^\(?-?\$?\s?-?(\d{1,3}(,\d{3})+|\d+)(\.\d{1,2})?\)?-?$`)
	reFile   = regexp.MustCompile(`(?i)^.+\.(pdf|docx?|xlsx?|rtf|txt|jpe?g|png|heic|tiff?|msg|eml|pptx?|html?|wpd|odt|mp3|mp4|m4a|zip|csv)$`)
	reCase   = regexp.MustCompile(`^(?:[A-Za-z0-9]{1,10}[-./ ]?){1,5}$`)
	reStreet = regexp.MustCompile(`(?i)^(\d+[A-Za-z]?\s+\S+(\s+\S+)*|p\.?\s?o\.?\s+box\s+\d+.*)$`)
	reClock  = regexp.MustCompile(`(?i)^\d{1,2}:\d{2}(:\d{2})?\s*([ap]\.?m\.?)?$`)
	reOrg    = regexp.MustCompile(`(?i)\b(llc|l\.l\.c|inc|corp|corporation|company|co|ltd|lp|llp|pllc|pc|bank|trust|church|school|district|university|hospital|clinic|insurance|association|assoc|foundation|county|city of|department|dept|agency|services|group|holdings|properties|credit union)\b\.?`)
)

var states = wordSet(`AL AK AZ AR CA CO CT DE FL GA HI ID IL IN IA KS KY LA ME MD MA MI MN MS MO MT NE NV NH NJ NM NY NC ND OH OK OR PA RI SC SD TN TX UT VT VA WA WV WI WY DC PR
 alabama alaska arizona arkansas california colorado connecticut delaware florida georgia hawaii idaho illinois indiana iowa kansas kentucky louisiana maine maryland massachusetts michigan minnesota mississippi missouri montana nebraska nevada ohio oklahoma oregon pennsylvania tennessee texas utah vermont virginia washington wisconsin wyoming`)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[strings.ToLower(w)] = true
	}
	return m
}

const kindShare = 0.9 // this much of a column must fit for it to be that kind

// kindOf is the narrowest kind that nearly every value fits.
func kindOf(vals []string) Kind {
	if len(vals) == 0 {
		return KindBlank
	}
	share := func(ok func(string) bool) float64 {
		n := 0
		for _, v := range vals {
			if ok(v) {
				n++
			}
		}
		return float64(n) / float64(len(vals))
	}
	is := func(ok func(string) bool) bool { return share(ok) >= kindShare }
	some := func(ok func(string) bool) bool { return share(ok) > 0 }
	switch {
	case is(reEmail.MatchString):
		return KindEmail
	case is(reUUID.MatchString):
		return KindID
	case is(reSSN.MatchString):
		return KindSSN
	case is(reEIN.MatchString):
		return KindEIN
	case is(reClock.MatchString):
		return KindClock
	case is(func(v string) bool { _, _, ok := parseDate(v, false); return ok }):
		if some(func(v string) bool { _, clock, _ := parseDate(v, false); return clock }) {
			return KindStamp
		}
		return KindDate
	case is(yesNo):
		return KindYesNo
	case is(func(v string) bool { return states[strings.ToLower(v)] }):
		return KindState
	case is(reZIP.MatchString) && len(vals) > 0 && !rising(vals):
		return KindZIP
	case is(func(v string) bool { return rePhone.MatchString(v) && digits(v) >= 10 }):
		return KindPhone
	case is(reInt.MatchString):
		if unique(vals) && len(vals) > 1 || share(func(v string) bool { return len(v) >= 4 }) >= kindShare {
			return KindID
		}
		return KindNumber
	case is(reMoney.MatchString) && (some(func(v string) bool { return strings.ContainsAny(v, "$,()") }) || share(twoPlaces) >= 0.8 && !hoursLike(vals)):
		return KindMoney
	case is(reNumber.MatchString), is(reMoney.MatchString):
		return KindNumber
	case is(reFile.MatchString):
		return KindFile
	case is(func(v string) bool { return reStreet.MatchString(v) && !reCaseNumber(v) }):
		return KindStreet
	case is(reCaseNumber):
		return KindCase
	case share(func(v string) bool { return len(v) > 60 || strings.Contains(v, "\n") }) > 0.4:
		return KindLong
	case share(reOrg.MatchString) > 0.6:
		return KindOrg
	case share(personLike) > 0.75:
		return KindPerson
	case is(func(v string) bool { return !strings.Contains(v, " ") }):
		return KindWord
	}
	return KindShort
}

func reCaseNumber(v string) bool {
	return digits(v) >= 2 && len(v) >= 4 && len(v) <= 30 && reCase.MatchString(v) && !reMoney.MatchString(v) && strings.Count(v, " ") <= 1 &&
		(strings.ContainsAny(v, "-./") || strings.IndexFunc(v, unicode.IsLetter) >= 0)
}

func twoPlaces(v string) bool {
	_, dec, ok := strings.Cut(v, ".")
	return ok && len(dec) == 2
}

// hoursLike keeps a column of billed hours (0.30, 1.50) from reading as money.
func hoursLike(vals []string) bool {
	for _, v := range vals {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 || f > 24 {
			return false
		}
	}
	return true
}

func yesNo(v string) bool {
	switch strings.ToLower(v) {
	case "yes", "no", "y", "n", "true", "false":
		return true
	}
	return false
}

func truth(v string) bool {
	switch strings.ToLower(v) {
	case "yes", "y", "true", "1", "x", "billed", "invoiced", "paid":
		return true
	}
	return false
}

func digits(v string) int {
	n := 0
	for _, r := range v {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}

func unique(vals []string) bool {
	seen := make(map[string]bool, len(vals))
	for _, v := range vals {
		if seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}

func rising(vals []string) bool {
	if len(vals) < 3 {
		return false
	}
	for i := 1; i < len(vals); i++ {
		if vals[i] <= vals[i-1] {
			return false
		}
	}
	return true
}

// personLike is two to four capitalized words, or Last, First.
func personLike(v string) bool {
	if digits(v) > 0 || len(v) > 60 || reOrg.MatchString(v) {
		return false
	}
	words := strings.Fields(strings.ReplaceAll(v, ",", " "))
	if len(words) < 2 || len(words) > 5 {
		return false
	}
	for _, w := range words {
		r := []rune(w)
		if !unicode.IsUpper(r[0]) && len(words) == 2 {
			return false
		}
	}
	a := strings.ToLower(strings.Trim(words[0], ".,"))
	b := strings.ToLower(strings.Trim(words[1], ".,"))
	if givenNames[a] || givenNames[b] {
		return true
	}
	return strings.Contains(v, ",") || len(words) == 2 && !caseWord(v)
}

var caseWords = regexp.MustCompile(`(?i)\b(v|vs|divorce|dissolution|estate|probate|will|trust|custody|support|modification|adoption|guardianship|bankruptcy|criminal|traffic|injury|closing|purchase|lease|contract|matter|case|defense|appeal|review|plan|planning|hearing|trial|deposition|mediation|conference|meeting|call|deadline|law|litigation|family|immigration|real|general)\b`)

func caseWord(v string) bool { return caseWords.MatchString(v) }

// givenNames tells a first name from a last name when a file has no headings.
var givenNames = wordSet(`james mary john patricia robert jennifer michael linda david elizabeth william barbara richard susan joseph jessica thomas sarah charles karen christopher lisa daniel nancy matthew betty anthony sandra mark margaret donald ashley steven kimberly andrew emily paul donna joshua michelle kenneth carol kevin amanda brian melissa timothy deborah ronald stephanie jason rebecca george laura edward sharon jeffrey cynthia ryan dorothy jacob amy nicholas kathleen gary angela eric shirley jonathan emma stephen brenda larry pamela justin nicole scott anna brandon samantha benjamin katherine samuel christine gregory debra alexander rachel patrick carolyn frank janet raymond maria jack olivia dennis heather jerry helen tyler catherine aaron diane jose julie adam victoria nathan joyce henry lauren zachary kelly douglas christina peter ruth kyle joan noah virginia ethan judith jeremy evelyn christian hannah walter andrea keith megan austin cheryl roger jacqueline terry madison sean teresa gerald abigail carl sophia dylan martha harold sara jordan gloria jesse janice bryan kathryn lawrence ann arthur isabella gabriel judy bruce charlotte logan julia billy grace joe amber alan alice juan jean elijah denise willie frances albert danielle wayne marilyn randy natalie vincent beverly mason diana roy brittany ralph theresa bobby kayla russell alexis philip doris eugene lori dana sam lee marcus tina omar luis carlos miguel ana rosa elena priya wei chen ellen joanne walt owen nora clara miles vera dale glen earl ray hazel iris`)

var dateLayouts = []struct {
	layout string
	clock  bool
}{
	{"1/2/2006", false}, {"2006-01-02", false}, {"1-2-2006", false}, {"1/2/06", false}, {"1.2.2006", false}, {"2006/1/2", false},
	{"Jan 2, 2006", false}, {"January 2, 2006", false}, {"2 Jan 2006", false}, {"2-Jan-2006", false}, {"2-Jan-06", false}, {"Mon, Jan 2, 2006", false}, {"Monday, January 2, 2006", false},
	{"1/2/2006 15:04", true}, {"1/2/2006 15:04:05", true}, {"1/2/2006 3:04 PM", true}, {"1/2/2006 3:04:05 PM", true}, {"1/2/06 3:04 PM", true},
	{"2006-01-02 15:04", true}, {"2006-01-02 15:04:05", true}, {"2006-01-02T15:04", true}, {"2006-01-02T15:04:05", true}, {time.RFC3339, true},
	{"2006-01-02 15:04:05 -0700", true}, {"2006-01-02 15:04:05 MST", true}, {"Jan 2, 2006 3:04 PM", true}, {"January 2, 2006 3:04 PM", true},
}

// parseDate reads one date. dayFirst is for a column whose dates put the day first.
func parseDate(v string, dayFirst bool) (t time.Time, clock, ok bool) {
	if len(v) < 6 || len(v) > 40 || digits(v) < 3 {
		return t, false, false
	}
	v = strings.NewReplacer(" am", " AM", " pm", " PM", "a.m.", "AM", "p.m.", "PM").Replace(strings.Join(strings.Fields(v), " "))
	if dayFirst {
		if a, rest, cut := strings.Cut(v, "/"); cut {
			if b, more, cut := strings.Cut(rest, "/"); cut {
				v = b + "/" + a + "/" + more
			}
		}
	}
	for _, l := range dateLayouts {
		if t, err := time.Parse(l.layout, v); err == nil {
			if l.clock && t.Hour() == 0 && t.Minute() == 0 {
				return t, false, true // a date a program wrote with midnight beside it
			}
			return t, l.clock, true
		}
	}
	return t, false, false
}

// dayFirst reports a column whose dates only make sense with the day before the month.
func dayFirst(vals []string) bool {
	day, month := 0, 0
	for _, v := range vals {
		a, rest, ok := strings.Cut(v, "/")
		b, _, ok2 := strings.Cut(rest, "/")
		if !ok || !ok2 {
			continue
		}
		if n, err := strconv.Atoi(a); err == nil && n > 12 && n <= 31 {
			day++
		}
		if n, err := strconv.Atoi(b); err == nil && n > 12 && n <= 31 {
			month++
		}
	}
	return day > 0 && month == 0
}

// Cents reads an amount exactly. It refuses anything with a fraction of a cent.
func Cents(v string) (int64, bool) {
	s := strings.NewReplacer("$", "", ",", "", " ", "", "USD", "").Replace(strings.TrimSpace(v))
	if s == "" {
		return 0, false
	}
	neg := false
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		neg, s = true, s[1:len(s)-1]
	}
	if r, ok := strings.CutSuffix(s, "-"); ok {
		neg, s = true, r
	}
	if r, ok := strings.CutPrefix(s, "-"); ok {
		neg, s = !neg, r
	}
	whole, dec, _ := strings.Cut(s, ".")
	for len(dec) > 2 && strings.HasSuffix(dec, "0") {
		dec = dec[:len(dec)-1]
	}
	if len(dec) > 2 || whole == "" && dec == "" || len(whole) > 12 {
		return 0, false
	}
	if whole == "" {
		whole = "0"
	}
	for len(dec) < 2 {
		dec += "0"
	}
	n, err := strconv.ParseUint(whole+dec, 10, 63)
	if err != nil {
		return 0, false
	}
	if neg {
		return -int64(n), true
	}
	return int64(n), true
}

// Dollars writes cents the way a person reads them.
func Dollars(c int64) string {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	w := strconv.FormatInt(c/100, 10)
	for i := len(w) - 3; i > 0; i -= 3 {
		w = w[:i] + "," + w[i:]
	}
	d := strconv.FormatInt(c%100, 10)
	if len(d) < 2 {
		d = "0" + d
	}
	return sign + "$" + w + "." + d
}

// fold is a name or heading without case, punctuation or extra spaces.
func fold(s string) string {
	var b strings.Builder
	space := false
	prev := rune(0)
	for _, r := range s {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			// "CaseName" and "Case Name" are the same heading.
			if space && b.Len() > 0 || unicode.IsUpper(r) && unicode.IsLower(prev) {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(unicode.ToLower(r))
		case r == '\'' || r == '’' || r == '.':
		default:
			space = true
		}
		prev = r
	}
	return b.String()
}

// nameKey is the same for "Mercer, Alice J." and "Alice Mercer".
func nameKey(s string) string {
	words := strings.Fields(strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		if r == '\'' || r == '’' || r == '.' {
			return -1
		}
		return ' '
	}, s)))
	keep := words[:0]
	for _, w := range words {
		switch w {
		case "mr", "mrs", "ms", "dr", "the", "llc", "inc":
			continue
		}
		if len([]rune(w)) > 1 {
			keep = append(keep, w)
		}
	}
	slices.Sort(keep)
	return strings.Join(keep, " ")
}

// SameName reports whether two ways of writing a name are one name.
func SameName(a, b string) bool { return nameKey(a) != "" && nameKey(a) == nameKey(b) }
