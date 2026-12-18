package admin

import (
	"regexp"
	"strings"
	"unicode"
)

// Mode chooses how a change is shown: "inline" values are short enough to
// show whole, "url" values have no spaces and are shown whole with their
// shared prefix dimmed, and "words" and "text" values highlight the changed
// words, inline or as before and after excerpts.
func (c auditChange) Mode() string {
	switch {
	case c.Before == "" || c.After == "" || len(c.Before)+len(c.After) <= 40:
		return "inline"
	case !strings.ContainsFunc(c.Before+c.After, unicode.IsSpace):
		return "url"
	case len(c.Before)+len(c.After) > 120 || strings.ContainsRune(c.Before+c.After, '\n'):
		return "text"
	default:
		return "words"
	}
}

// Prefix returns the part of both values up to the last shared slash.
func (c auditChange) Prefix() string {
	n := 0
	for n < len(c.Before) && n < len(c.After) && c.Before[n] == c.After[n] {
		n++
	}
	return c.Before[:strings.LastIndexByte(c.Before[:n], '/')+1]
}

type auditDiff struct {
	Before, After []diffSegment
	// Removed and Added report whether any text was removed or added.
	Removed, Added bool
	// Shortened is set if unchanged text was left out of the excerpts.
	Shortened bool
}

// Diff marks the words that differ between the values. For long text, it
// keeps only the changed passages and some context.
func (c auditChange) Diff() auditDiff {
	before, after := wordDiff(c.Before, c.After)
	if c.Mode() != "text" {
		return auditDiff{Before: before, After: after}
	}
	diff := auditDiff{Removed: anyChanged(before), Added: anyChanged(after)}
	var shortenedBefore, shortenedAfter bool
	diff.Before, shortenedBefore = excerpt(before)
	diff.After, shortenedAfter = excerpt(after)
	// A side without changes is only shown in the full text.
	diff.Shortened = shortenedBefore && diff.Removed || shortenedAfter && diff.Added || !diff.Removed || !diff.Added
	return diff
}

func anyChanged(segments []diffSegment) bool {
	for _, segment := range segments {
		if segment.Changed {
			return true
		}
	}
	return false
}

type diffSegment struct {
	Text    string
	Changed bool
	// Gap marks unchanged text that was left out.
	Gap bool
}

// diffContext is the number of characters kept around each change in excerpts.
const diffContext = 40

// Words, runs of whitespace, and single punctuation marks are compared separately.
var diffTokens = regexp.MustCompile(`\s+|[\p{L}\p{N}]+|[^\s\p{L}\p{N}]`)

// Values without whitespace, such as URLs, are compared by path segment.
var diffSegments = regexp.MustCompile(`[^/?&=#]+|[/?&=#]`)

// maxDiffCells bounds the work of the word comparison table.
const maxDiffCells = 1_000_000

// wordDiff marks the words that differ between before and after. If the texts
// are too long to compare, it marks them as entirely changed.
func wordDiff(before, after string) (old, new []diffSegment) {
	tokens := diffTokens
	if !strings.ContainsFunc(before+after, unicode.IsSpace) {
		tokens = diffSegments
	}
	a, b := tokens.FindAllString(before, -1), tokens.FindAllString(after, -1)
	if len(a)*len(b) > maxDiffCells {
		return []diffSegment{{Text: before, Changed: true}}, []diffSegment{{Text: after, Changed: true}}
	}
	// common[i][j] is the length of the longest common subsequence of a[i:] and b[j:].
	common := make([][]int32, len(a)+1)
	for i := range common {
		common[i] = make([]int32, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	add := func(segments []diffSegment, text string, changed bool) []diffSegment {
		if n := len(segments); n > 0 && segments[n-1].Changed == changed {
			segments[n-1].Text += text
			return segments
		}
		return append(segments, diffSegment{Text: text, Changed: changed})
	}
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			old, new = add(old, a[i], false), add(new, b[j], false)
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && common[i+1][j] >= common[i][j+1]:
			old = add(old, a[i], true)
			i++
		default:
			new = add(new, b[j], true)
			j++
		}
	}
	return joinChanges(old), joinChanges(new)
}

// joinChanges merges changed tokens separated only by unchanged whitespace,
// and never marks leading or trailing whitespace as changed.
func joinChanges(segments []diffSegment) []diffSegment {
	var joined []diffSegment
	add := func(text string, changed bool) {
		if text == "" {
			return
		}
		if n := len(joined); n > 0 && joined[n-1].Changed == changed {
			joined[n-1].Text += text
			return
		}
		joined = append(joined, diffSegment{Text: text, Changed: changed})
	}
	for i, segment := range segments {
		blank := strings.TrimSpace(segment.Text) == ""
		between := i > 0 && i+1 < len(segments) && segments[i-1].Changed && segments[i+1].Changed
		switch {
		case !segment.Changed && blank && between:
			add(segment.Text, true)
		case segment.Changed:
			text := strings.TrimLeftFunc(segment.Text, unicode.IsSpace)
			add(segment.Text[:len(segment.Text)-len(text)], false)
			trimmed := strings.TrimRightFunc(text, unicode.IsSpace)
			add(trimmed, true)
			add(text[len(trimmed):], false)
		default:
			add(segment.Text, false)
		}
	}
	return joined
}

// excerpt shortens unchanged text that is far from any change, cutting only
// at whitespace.
func excerpt(segments []diffSegment) ([]diffSegment, bool) {
	var out []diffSegment
	shortened := false
	for i, segment := range segments {
		text := segment.Text
		head, tail := 0, len(text)
		if i > 0 {
			head = cutAfter(text, diffContext)
		}
		if i < len(segments)-1 {
			tail = cutBefore(text, diffContext)
		}
		if segment.Changed || len(segments) == 1 || head+diffContext/2 >= tail {
			out = append(out, segment)
			continue
		}
		shortened = true
		if head > 0 {
			out = append(out, diffSegment{Text: text[:head]})
		}
		out = append(out, diffSegment{Gap: true})
		if tail < len(text) {
			out = append(out, diffSegment{Text: text[tail:]})
		}
	}
	return out, shortened
}

// cutAfter returns the byte offset of the first whitespace at least n
// characters into text, or len(text).
func cutAfter(text string, n int) int {
	for offset := range text {
		if n--; n < 0 && unicode.IsSpace(rune(text[offset])) {
			return offset
		}
	}
	return len(text)
}

// cutBefore returns the byte offset just after the last whitespace at least n
// characters before the end of text, or 0.
func cutBefore(text string, n int) int {
	runes := []rune(text)
	for i := len(runes) - n - 1; i >= 0; i-- {
		if unicode.IsSpace(runes[i]) {
			return len(string(runes[:i+1]))
		}
	}
	return 0
}
