package safety

import (
	"cmp"
	"encoding/binary"
	"iter"
	"math"
	"math/bits"
	"regexp"
	"regexp/syntax"
	"slices"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Go finds one match in linear time, but not all of them: for each, it can read
// far ahead for a longer one that isn't there, such as a name of two words whose
// second word is missing.
//
// A linear expression reads the text backwards first. For every place, that tells
// with which instructions of the expression a match can still be reached. Then it
// reads forwards from where a match can start, and takes the first way, in the
// order of regexp, that leads to a match. So it never reads ahead. Backwards, the
// instructions of a place are one state, and each step from a state is only worked
// out once. That is faster than regexp, too.
type linear struct {
	expression string
	groups     int
	once       sync.Once
	prog       *syntax.Prog
	bounds     []rune // where a class of characters begins that are all the same to the expression
	ascii      [utf8.RuneSelf]uint8
	narrow     int       // the number of classes with ASCII
	before     links     // for an instruction, those that lead to it without a character
	taking     links     // and those that take one
	pool       sync.Pool // of *reader
}

// linearly is for an expression that matches no empty text.
func linearly(re *regexp.Regexp) *linear {
	return &linear{expression: re.String(), groups: re.NumSubexp()} // not re, which takes much memory
}

// links has the numbers of some instructions for each of them.
type links struct{ ends, from []uint32 }

func (l links) to(pc uint32) []uint32 {
	if pc == 0 {
		return l.from[:l.ends[0]]
	}
	return l.from[l.ends[pc-1]:l.ends[pc]]
}

// linksOf takes pairs of an instruction and the one before it.
func linksOf(pairs [][2]uint32, n int) links {
	slices.SortFunc(pairs, func(a, b [2]uint32) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) })
	l := links{make([]uint32, n), make([]uint32, len(pairs))}
	for i, p := range pairs {
		l.from[i] = p[1]
		l.ends[p[0]] = uint32(i + 1)
	}
	for i := 1; i < n; i++ {
		l.ends[i] = max(l.ends[i], l.ends[i-1])
	}
	return l
}

func (l *linear) prepare() {
	tree, err := syntax.Parse(l.expression, syntax.Perl)
	if err != nil {
		panic(err)
	}
	if l.prog, err = syntax.Compile(tree.Simplify()); err != nil {
		panic(err)
	}
	if len(l.prog.Inst) > math.MaxUint16 {
		panic("too long: " + l.expression)
	}
	l.prog.Inst = slices.Clone(l.prog.Inst)
	var classes [][]rune // many are the same
	var before, taking [][2]uint32
	for i := range l.prog.Inst {
		in, pc := &l.prog.Inst[i], uint32(i)
		switch in.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			before = append(before, [2]uint32{in.Out, pc}, [2]uint32{in.Arg, pc})
		case syntax.InstCapture, syntax.InstNop, syntax.InstEmptyWidth:
			before = append(before, [2]uint32{in.Out, pc})
		case syntax.InstRune, syntax.InstRune1, syntax.InstRuneAny, syntax.InstRuneAnyNotNL:
			taking = append(taking, [2]uint32{in.Out, pc})
			k := slices.IndexFunc(classes, func(c []rune) bool { return slices.Equal(c, in.Rune) })
			if k < 0 {
				k, classes = len(classes), append(classes, slices.Clone(in.Rune))
			}
			in.Rune = classes[k]
		}
		if len(in.Rune) == 1 { // with other cases, perhaps
			l.bounds = append(l.bounds, in.Rune[0], in.Rune[0]+1)
			for r := unicode.SimpleFold(in.Rune[0]); r != in.Rune[0]; r = unicode.SimpleFold(r) {
				l.bounds = append(l.bounds, r, r+1)
			}
			continue
		}
		for k := 0; k < len(in.Rune); k += 2 {
			l.bounds = append(l.bounds, in.Rune[k], in.Rune[k+1]+1)
		}
	}
	l.bounds = append(l.bounds, '\n', '\n'+1, '0', '9'+1, 'A', 'Z'+1, '_', '_'+1, 'a', 'z'+1) // see sideOf
	l.before, l.taking = linksOf(before, len(l.prog.Inst)), linksOf(taking, len(l.prog.Inst))
	slices.Sort(l.bounds)
	l.bounds = slices.Clone(slices.Compact(l.bounds))
	for c := range l.ascii {
		l.ascii[c] = uint8(l.class(rune(c)))
	}
	l.narrow = int(l.ascii[len(l.ascii)-1]) + 1
	l.pool.New = func() any {
		n := len(l.prog.Inst)
		return &reader{linear: l, last: new(state), ids: map[string]int32{}, wide: map[way]int32{}, marks: make(set, (n+63)/64), found: make([]int, 2*l.groups+2), seen: make([]int, n)}
	}
}

// class is the number of bounds up to c.
func (l *linear) class(c rune) int {
	n, _ := slices.BinarySearch(l.bounds, c+1)
	return n
}

// find yields what FindAllStringSubmatchIndex(text, -1) returns, one after the
// other, since a list of 200,000 matches takes 50 MB. The next one overwrites it.
func (l *linear) find(text string) iter.Seq[[]int] {
	return func(yield func([]int) bool) {
		r := l.read(text)
		defer r.done()
		for m := r.next(0); m != nil && yield(m); {
			m = r.next(m[1])
		}
	}
}

// first is FindStringSubmatchIndex.
func (l *linear) first(text string) []int {
	r := l.read(text)
	defer r.done()
	return slices.Clone(r.next(0))
}

func (l *linear) MatchString(text string) bool {
	r := l.read(text)
	defer r.done()
	return r.next(0) != nil
}

// side is what \b, ^ and $ can tell of a character next to them.
type side uint8

const (
	noSide side = iota // the start or the end of the text
	newline
	wordSide
	otherSide
)

func sideOf(r rune) side {
	switch {
	case r == '\n':
		return newline
	case syntax.IsWordChar(r):
		return wordSide
	}
	return otherSide
}

var sides = [...]rune{noSide: -1, newline: '\n', wordSide: 'a', otherSide: ' '}

// set has a bit for each instruction.
type set []uint64

func (s set) has(pc uint32) bool { return s[pc/64]&(1<<(pc%64)) != 0 }
func (s set) add(pc uint32)      { s[pc/64] |= 1 << (pc % 64) }

// state is what can follow a place. Few of the instructions can, mostly.
type state struct {
	takes string // the instructions that take the next character and can reach a match then, as two bytes each
	next  side   // of the next character
	live  [4]live
	ascii []int16 // for a class of characters, the step back over one
}

// live is all that can reach a match, by the side of the character in front.
type live struct {
	known, start bool // start: a match can start here
	all          []uint16
	set          set // the same, once a match went through here
}

func (l *live) bits(words int) set {
	if l.set == nil {
		l.set = make(set, words)
		for _, pc := range l.all {
			l.set.add(uint32(pc))
		}
	}
	return l.set
}

// way is a step back over a character that isn't ASCII.
type way struct {
	from  int32
	class int
}

// reader reads one text. The states stay for the next one.
type reader struct {
	*linear
	last   *state // at the end of a text
	states []*state
	ids    map[string]int32
	wide   map[way]int32

	text   string
	at     *[]int32 // for each place twice its state, +1 if a match can start, or -1 inside a character
	short  []int32  // for a short text
	blocks []block
	lo, hi int // the places whose states are there

	key   []byte
	marks set // empty between two uses
	reach []uint16
	found []int // the match
	seen  []int // the turn in which follow came to an instruction
	turn  int
}

// block is a part of the text that was read with one set of states.
type block struct {
	lo, hi int
	end    *state // at hi
}

// maxStates keeps the memory small. Most texts need less than a hundred. With
// more, the states of each block are worked out again when they are needed. Only
// keepStates stay for the next text, since there are many expressions.
const maxStates, keepStates = 1000, 200

// A reader keeps the places of a short text. All share those of long ones.
const shortText = 1000

var places = sync.Pool{New: func() any { return new([]int32) }}

func (l *linear) read(text string) *reader {
	l.once.Do(l.prepare)
	r := l.pool.Get().(*reader)
	r.text, r.at, r.blocks = text, &r.short, r.blocks[:0]
	if len(text) > shortText {
		r.at = places.Get().(*[]int32)
	}
	*r.at = slices.Grow((*r.at)[:0], len(text)+1)[:len(text)+1]
	end := r.last
	for hi := len(text); ; hi = r.lo {
		r.back(hi, end, 0, maxStates)
		r.blocks = append(r.blocks, block{r.lo, hi, end})
		if r.lo == 0 {
			break
		}
		end = r.states[(*r.at)[r.lo]/2]
		r.forget()
	}
	if s := r.states[(*r.at)[0]/2]; r.alive(s, noSide).start {
		(*r.at)[0] |= 1
	}
	return r
}

func (r *reader) done() {
	if len(r.states) > keepStates || len(r.wide) > 10*keepStates {
		r.forget()
	}
	if r.at != &r.short {
		places.Put(r.at)
	}
	r.text, r.at = "", nil
	clear(r.blocks)
	r.pool.Put(r)
}

func (r *reader) forget() {
	r.states = nil
	clear(r.ids)
	clear(r.wide)
}

// back reads backwards from hi, where the state is end, to lo or until there are
// too many states.
func (r *reader) back(hi int, end *state, lo, most int) {
	at, i, id := *r.at, hi, r.stateLike(end)
	old := at[hi] & 1
	at[hi] = id * 2
	if hi < len(r.text) {
		at[hi] |= old
	}
	for i > lo && len(r.states) <= most && len(r.wide) <= 10*most {
		var to int32
		size := 1
		if c := r.text[i-1]; c < utf8.RuneSelf {
			known := &r.states[id].ascii[r.ascii[c]]
			if to = int32(*known); to == 0 {
				to = r.step(id, rune(c))
				*known = int16(to)
			}
		} else {
			var c rune
			c, size = utf8.DecodeLastRuneInString(r.text[:i])
			over := way{id, r.class(c)}
			if to = r.wide[over]; to == 0 {
				to = r.step(id, c)
				r.wide[over] = to
			}
		}
		at[i] |= to & 1
		for range size - 1 {
			i--
			at[i] = -1
		}
		i--
		id = to / 2
		at[i] = id * 2
	}
	r.lo, r.hi = i, hi
}

// step goes back over c. It returns twice the state in front, +1 if a match can
// start behind c.
func (r *reader) step(id int32, c rune) int32 {
	front := sideOf(c)
	live := r.alive(r.states[id], front)
	for _, pc := range live.all {
		for _, pc := range r.taking.to(uint32(pc)) {
			if !r.marks.has(pc) && r.prog.Inst[pc].MatchRune(c) {
				r.marks.add(pc)
			}
		}
	}
	r.key = r.key[:0]
	for w, b := range r.marks {
		for ; b != 0; b &= b - 1 {
			r.key = binary.LittleEndian.AppendUint16(r.key, uint16(w*64+bits.TrailingZeros64(b)))
		}
	}
	clear(r.marks)
	to := 2 * r.state(front)
	if live.start {
		to++
	}
	return to
}

// state is the one in which the instructions of r.key take the next character.
func (r *reader) state(next side) int32 {
	r.key = append(r.key, byte(next))
	id, ok := r.ids[string(r.key)]
	if !ok {
		if len(r.states) == 0 {
			r.states = append(r.states, nil) // a step to 0 isn't known yet
		}
		id = int32(len(r.states))
		key := string(r.key)
		r.states = append(r.states, &state{takes: key[:len(key)-1], next: next, ascii: make([]int16, r.narrow)})
		r.ids[key] = id
	}
	return id
}

func (r *reader) stateLike(s *state) int32 {
	r.key = append(r.key[:0], s.takes...)
	return r.state(s.next)
}

// alive has the instructions that can reach a match from s behind a character.
func (r *reader) alive(s *state, front side) *live {
	l := &s.live[front]
	if l.known {
		return l
	}
	r.reach = r.reach[:0]
	add := func(pc uint32) {
		r.marks.add(pc)
		r.reach = append(r.reach, uint16(pc))
	}
	for i := 0; i < len(s.takes); i += 2 {
		add(uint32(s.takes[i]) | uint32(s.takes[i+1])<<8)
	}
	for pc := range r.prog.Inst {
		if r.prog.Inst[pc].Op == syntax.InstMatch {
			add(uint32(pc))
		}
	}
	here := syntax.EmptyOpContext(sides[front], sides[s.next])
	for i := 0; i < len(r.reach); i++ {
		for _, pc := range r.before.to(uint32(r.reach[i])) {
			in := &r.prog.Inst[pc]
			if !r.marks.has(pc) && (in.Op != syntax.InstEmptyWidth || syntax.EmptyOp(in.Arg)&^here == 0) {
				add(pc)
			}
		}
	}
	*l = live{known: true, start: r.marks.has(uint32(r.prog.Start)), all: slices.Clone(r.reach)}
	clear(r.marks)
	return l
}

// next finds the first match that starts at or behind at, as in FindAll. The one
// after that overwrites it.
func (r *reader) next(at int) []int {
	places := *r.at
	for i := at; i < len(places); i++ {
		if places[i] > 0 && places[i]&1 != 0 {
			front := noSide
			if i > 0 {
				c, _ := utf8.DecodeLastRuneInString(r.text[:i])
				front = sideOf(c)
			}
			return r.match(i, front)
		}
	}
	return nil
}

// nextIn is next for text[at:], as if the text began there. Inside a character,
// that is the same.
func (r *reader) nextIn(at int) []int {
	if (*r.at)[at] >= 0 && r.alive(r.stateAt(at), noSide).start {
		return r.match(at, noSide)
	}
	return r.next(at + 1)
}

func (r *reader) stateAt(i int) *state {
	if i < r.lo || i > r.hi {
		n, _ := slices.BinarySearchFunc(r.blocks, i, func(b block, i int) int { return i - b.lo }) // they begin at the end
		b := r.blocks[n]
		r.forget()
		start := (*r.at)[b.lo] & 1
		r.back(b.hi, b.end, b.lo, len(r.text))
		(*r.at)[b.lo] |= start
	}
	return r.states[(*r.at)[i]/2]
}

// match returns the match that starts at i, where there is one.
func (r *reader) match(i int, front side) []int {
	m := r.found
	for k := range m {
		m[k] = -1
	}
	m[0] = i
	for pc := uint32(r.prog.Start); ; {
		s := r.stateAt(i)
		r.turn++
		pc, _ = r.follow(pc, r.alive(s, front).bits(len(r.marks)), i, m)
		if r.prog.Inst[pc].Op == syntax.InstMatch {
			m[1] = i
			return m
		}
		pc, front = r.prog.Inst[pc].Out, s.next
		for i++; (*r.at)[i] < 0; i++ {
		}
	}
}

// follow finds the first instruction behind pc that takes a character or is the
// end, of those that can reach a match.
func (r *reader) follow(pc uint32, live set, i int, m []int) (uint32, bool) {
	for live.has(pc) && r.seen[pc] != r.turn {
		r.seen[pc] = r.turn
		switch in := &r.prog.Inst[pc]; in.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			if to, ok := r.follow(in.Out, live, i, m); ok {
				return to, true
			}
			pc = in.Arg
		case syntax.InstCapture:
			old := m[in.Arg]
			m[in.Arg] = i
			to, ok := r.follow(in.Out, live, i, m)
			if !ok {
				m[in.Arg] = old
			}
			return to, ok
		case syntax.InstNop, syntax.InstEmptyWidth:
			pc = in.Out
		default:
			return pc, true
		}
	}
	return 0, false
}
