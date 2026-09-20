package eval

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

type Case struct {
	ID             string   `json:"id"`
	Language       string   `json:"language"`
	EML            string   `json:"eml"`
	ExpectedLabels []string `json:"expected_labels"`
	ExpectSpamDump bool     `json:"expect_spam_dump"`
}

type Counts struct {
	TP, FP, FN int
}

type Report struct {
	Cases      int
	SpamDump   Counts
	ByLabel    map[string]Counts
	ByLanguage map[string]map[string]Counts
}

func LoadGolden(path string) ([]Case, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Case
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var c Case
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		out = append(out, c)
	}
	return out, sc.Err()
}

func (r *Report) Add(lang string, expected, got []string, expectDump, gotDump bool) {
	r.Cases++
	if r.ByLabel == nil {
		r.ByLabel = map[string]Counts{}
	}
	if r.ByLanguage == nil {
		r.ByLanguage = map[string]map[string]Counts{}
	}
	if lang == "" {
		lang = "und"
	}
	scoreDump := func(c Counts, exp, got bool) Counts {
		switch {
		case exp && got:
			c.TP++
		case !exp && got:
			c.FP++
		case exp && !got:
			c.FN++
		}
		return c
	}
	r.SpamDump = scoreDump(r.SpamDump, expectDump, gotDump)
	expSet := toSet(expected)
	gotSet := toSet(got)
	keys := map[string]struct{}{}
	for k := range expSet {
		keys[k] = struct{}{}
	}
	for k := range gotSet {
		keys[k] = struct{}{}
	}
	for k := range keys {
		c := r.ByLabel[k]
		switch {
		case expSet[k] && gotSet[k]:
			c.TP++
		case !expSet[k] && gotSet[k]:
			c.FP++
		case expSet[k] && !gotSet[k]:
			c.FN++
		}
		r.ByLabel[k] = c
		if r.ByLanguage[lang] == nil {
			r.ByLanguage[lang] = map[string]Counts{}
		}
		lc := r.ByLanguage[lang][k]
		switch {
		case expSet[k] && gotSet[k]:
			lc.TP++
		case !expSet[k] && gotSet[k]:
			lc.FP++
		case expSet[k] && !gotSet[k]:
			lc.FN++
		}
		r.ByLanguage[lang][k] = lc
	}
}

func (c Counts) Precision() float64 {
	if c.TP+c.FP == 0 {
		return 0
	}
	return float64(c.TP) / float64(c.TP+c.FP)
}

func (c Counts) Recall() float64 {
	if c.TP+c.FN == 0 {
		return 0
	}
	return float64(c.TP) / float64(c.TP+c.FN)
}

func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "cases: %d\n", r.Cases)
	fmt.Fprintf(&b, "spam_dump precision=%.3f recall=%.3f tp=%d fp=%d fn=%d\n",
		r.SpamDump.Precision(), r.SpamDump.Recall(), r.SpamDump.TP, r.SpamDump.FP, r.SpamDump.FN)
	labels := make([]string, 0, len(r.ByLabel))
	for k := range r.ByLabel {
		labels = append(labels, k)
	}
	sort.Strings(labels)
	for _, k := range labels {
		c := r.ByLabel[k]
		fmt.Fprintf(&b, "label %s precision=%.3f recall=%.3f tp=%d fp=%d fn=%d\n",
			k, c.Precision(), c.Recall(), c.TP, c.FP, c.FN)
	}
	langs := make([]string, 0, len(r.ByLanguage))
	for k := range r.ByLanguage {
		langs = append(langs, k)
	}
	sort.Strings(langs)
	for _, lang := range langs {
		fmt.Fprintf(&b, "language %s\n", lang)
		ls := make([]string, 0, len(r.ByLanguage[lang]))
		for k := range r.ByLanguage[lang] {
			ls = append(ls, k)
		}
		sort.Strings(ls)
		for _, k := range ls {
			c := r.ByLanguage[lang][k]
			fmt.Fprintf(&b, "  %s precision=%.3f recall=%.3f\n", k, c.Precision(), c.Recall())
		}
	}
	return b.String()
}

func toSet(in []string) map[string]bool {
	out := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" {
			out[s] = true
		}
	}
	return out
}
