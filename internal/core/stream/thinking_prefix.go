package stream

import (
	"strings"
	"unicode"
)

const (
	thinkingOpenTag  = "<thinking>"
	thinkingCloseTag = "</thinking>"
	maxThinkingProbe = 1024
)

// EmptyThinkingPrefix removes empty thinking tags at the start of assistant text.
// It delays a partial match until the next fragment or the end of the text.
type EmptyThinkingPrefix struct {
	pending string
	started bool
}

func (p *EmptyThinkingPrefix) WriteText(fragment string) string {
	if p.started || fragment == "" {
		return fragment
	}
	text := p.pending + fragment
	p.pending = ""
	var whitespace string
	for {
		candidate := strings.TrimLeftFunc(text, unicode.IsSpace)
		if candidate == "" {
			return whitespace + text
		}
		leading := text[:len(text)-len(candidate)]
		switch {
		case strings.HasPrefix(candidate, thinkingOpenTag):
			inside := strings.TrimLeftFunc(candidate[len(thinkingOpenTag):], unicode.IsSpace)
			if strings.HasPrefix(inside, thinkingCloseTag) && len(candidate)-len(inside)+len(thinkingCloseTag) <= maxThinkingProbe {
				whitespace += leading
				text = inside[len(thinkingCloseTag):]
				continue
			}
			if strings.HasPrefix(thinkingCloseTag, inside) && len(candidate) < maxThinkingProbe {
				p.pending = strings.Clone(candidate)
				return whitespace + leading
			}
		case strings.HasPrefix(thinkingOpenTag, candidate):
			p.pending = strings.Clone(candidate)
			return whitespace + leading
		}
		p.started = true
		return whitespace + text
	}
}

func (p *EmptyThinkingPrefix) Pending() bool { return p.pending != "" }

// Finish releases a partial tag as ordinary text.
func (p *EmptyThinkingPrefix) Finish() string {
	p.started = true
	text := p.pending
	p.pending = ""
	return text
}

func StripEmptyThinkingPrefix(text string) string {
	var prefix EmptyThinkingPrefix
	return prefix.WriteText(text) + prefix.Finish()
}
