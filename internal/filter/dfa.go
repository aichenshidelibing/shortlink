package filter

import (
	"regexp"
	"sync"
	"unicode"
)

type Node struct {
	Children map[rune]*Node
	IsEnd    bool
	Level    int
}

type DFA struct {
	mu         sync.RWMutex
	root       *Node
	wordMap    map[string]int
	whiteList  []string
	whiteRegex []*regexp.Regexp
}

func NewDFA() *DFA {
	return &DFA{
		root:    &Node{Children: make(map[rune]*Node)},
		wordMap: make(map[string]int),
	}
}

func (d *DFA) AddWord(word string, level int) {
	if word == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	node := d.root
	for _, r := range word {
		if node.Children == nil {
			node.Children = make(map[rune]*Node)
		}
		if _, ok := node.Children[r]; !ok {
			node.Children[r] = &Node{Children: make(map[rune]*Node)}
		}
		node = node.Children[r]
	}
	node.IsEnd = true
	if level > node.Level {
		node.Level = level
	}
	if prev, ok := d.wordMap[word]; !ok || level > prev {
		d.wordMap[word] = level
	}
}

func (d *DFA) RemoveWord(word string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.wordMap, word)
	d.rebuild()
}

func (d *DFA) rebuild() {
	d.root = &Node{Children: make(map[rune]*Node)}
	for word, level := range d.wordMap {
		if word == "" {
			continue
		}
		node := d.root
		for _, r := range word {
			if node.Children == nil {
				node.Children = make(map[rune]*Node)
			}
			if _, ok := node.Children[r]; !ok {
				node.Children[r] = &Node{Children: make(map[rune]*Node)}
			}
			node = node.Children[r]
		}
		node.IsEnd = true
		if level > node.Level {
			node.Level = level
		}
	}
}

func (d *DFA) ReloadWords(words map[string]int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	copied := make(map[string]int, len(words))
	for word, level := range words {
		if word == "" {
			continue
		}
		if prev, ok := copied[word]; !ok || level > prev {
			copied[word] = level
		}
	}
	d.wordMap = copied
	d.rebuild()
}

func (d *DFA) SetWhiteList(exact []string, regex []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.whiteList = append([]string(nil), exact...)
	compiled := make([]*regexp.Regexp, 0, len(regex))
	for _, pat := range regex {
		if pat == "" {
			continue
		}
		if re, err := regexp.Compile(pat); err == nil {
			compiled = append(compiled, re)
		}
	}
	d.whiteRegex = compiled
}

func (d *DFA) Check(text string) (found bool, level int, match string) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		node := d.root
		for j := i; j < len(runes); j++ {
			r := runes[j]
			if node.Children == nil {
				break
			}
			if next, ok := node.Children[r]; ok {
				node = next
				if node.IsEnd {
					candidate := string(runes[i : j+1])
					if !d.inWhiteList(candidate) && (!found || node.Level > level) {
						found = true
						level = node.Level
						match = candidate
					}
				}
			} else {
				break
			}
		}
	}
	return found, level, match
}

func (d *DFA) inWhiteList(word string) bool {
	for _, w := range d.whiteList {
		if w == word {
			return true
		}
	}
	for _, re := range d.whiteRegex {
		if re.MatchString(word) {
			return true
		}
	}
	return false
}

func NormalizeText(text string) string {
	var sb []rune
	for _, r := range text {
		switch {
		case r >= 'A' && r <= 'Z':
			sb = append(sb, unicode.ToLower(r))
		case r >= 'a' && r <= 'z':
			sb = append(sb, r)
		case r >= '0' && r <= '9':
			sb = append(sb, r)
		case r >= '一' && r <= '鿿':
			sb = append(sb, r)
		default:
			sb = append(sb, r)
		}
	}
	return string(sb)
}
