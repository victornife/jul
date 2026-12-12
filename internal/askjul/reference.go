// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"regexp"
	"strings"
	"sync"
)

// Whether a question leans on an earlier turn decides three things: whether a
// fresh session must ask for clarification, whether carried turns are sent,
// and whether carried terms steer retrieval. Getting it wrong either blocks a
// self-contained question or drops a genuine follow-up's context.
//
// The decision is a shallow parse over closed word classes (auxiliaries,
// prepositions, conjunctions, determiners), which do not grow with the
// documentation's vocabulary. The one open-class judgement, whether a word
// after "and" is a noun, uses the nouns of the embedded documentation. Each candidate word is judged by its role in its
// own clause:
//
//   - A clause runs to punctuation or a conjunction. "And" joining nouns
//     ("gRPC and WASM") stays inside it; "and" before a predicate ("and
//     enable retries") ends it.
//   - "that" is a conjunction or relative pronoun when a finite verb of its
//     own clause follows; otherwise it is a demonstrative ("that route for
//     HTTPS traffic") or a pronoun ("validate that"). A finite verb agrees
//     with its subject's head, may follow a prepositional phrase ("requests
//     with a trailing slash reach the upstream"), and is never the word after
//     "to" ("that route to have a timeout").
//   - Pronouns resolve within the question only to an earlier clause.
//   - "the same N" needs a standard of comparison: an "as" complement naming
//     something, or a set in its clause to range over.
//
// Lookahead past either end of the question yields an end marker, so no rule
// can index out of range.

var referenceToken = regexp.MustCompile(`(?i)[a-z0-9]+(?:'[a-z]+)?(?:[_.\-/+][a-z0-9]+)*|[?!,;:()]`)

type refToken struct {
	text string // as written, for telling acronyms from verbs
	word string // lower case
}

type parsedQuestion []refToken

func parseQuestion(question string) parsedQuestion {
	raw := referenceToken.FindAllString(strings.ReplaceAll(question, "’", "'"), -1)
	q := make(parsedQuestion, len(raw))
	for i, text := range raw {
		q[i] = refToken{text: text, word: strings.ToLower(text)}
	}
	return q
}

// at returns the token at i, or the end marker (empty word) outside q.
func (q parsedQuestion) at(i int) refToken {
	if i < 0 || i >= len(q) {
		return refToken{}
	}
	return q[i]
}

func wordSet(words string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, w := range strings.Fields(words) {
		set[w] = struct{}{}
	}
	return set
}

func in(set map[string]struct{}, word string) bool {
	_, ok := set[word]
	return ok
}

var (
	finiteVerbs = wordSet(`is are was were am be been do does did has have had can could will would shall
		should may might must isn't aren't wasn't weren't doesn't don't didn't hasn't haven't hadn't
		can't cannot won't wouldn't shouldn't mustn't`)
	prepositions = wordSet(`of for in on at with from about by to into onto over under after before without
		via through like than between against across per within upon behind beyond toward towards`)
	// conjunctions end a clause.
	conjunctions = wordSet(`and but or nor so because although though unless whereas while if whether when
		whenever then`)
	// pointing words precede a demonstrative or pronoun "that", never a
	// conjunction: "does that route", "of that", "if that route".
	pointing = wordSet(`is are was were am be been do does did has have had can could will would shall should
		may might must isn't aren't wasn't weren't doesn't don't didn't hasn't haven't hadn't can't cannot
		won't wouldn't shouldn't mustn't of for in on at with from about by to into onto over under after
		before without via through like than between against across per within upon if whether when
		whenever why how what where which who whom whose because since while unless until and or but nor
		then also just only even`)
	// thatConjunctions make the following "that" a conjunction ("so that").
	thatConjunctions = wordSet(`so such now given provided providing assuming except considering`)
	// clauseOpeners cannot follow a demonstrative "that": "that the route is",
	// "that it works".
	clauseOpeners = wordSet(`the a an my your our their his her its this these those every each all no some
		any i we you he she it they there jul it's there's`)
	// extrapositionParticiples can follow a dummy "it" like an adjective
	// ("Is it required to restart?"); other participles describe a thing
	// already discussed ("Is it configured to accept gRPC?").
	extrapositionParticiples = wordSet(`required recommended allowed permitted advised preferred
		discouraged forbidden`)
	irregularParticiples = wordSet(`set put made built meant used run kept sent bound held read shut cut let
		split spread hit found left lost done got`)
	// objectStarts begin an object: a determiner or an object pronoun.
	objectStarts = wordSet(`the a an my your our their his her its this these those every each it them me us
		him`)
	determiners = wordSet(`the a an my your our their his her its this these those every each all both some
		any no`)
	articles = wordSet(`the a an`)
	// adverbs may sit between a verb and its object ("only the", "also the").
	adverbs = wordSet(`not only also just even still always never all both exactly really already then
		up down out off back`)
	singularAuxiliaries = wordSet(`is was has does isn't wasn't hasn't doesn't`)
	pluralAuxiliaries   = wordSet(`are were have do aren't weren't haven't don't`)
	// intransitiveVerbs commonly end a clause without an object ("redirects
	// to HTTPS work", "the route matches").
	intransitiveVerbs = wordSet(`work works happen happens fail fails succeed succeeds apply applies match
		matches exist exists`)
	// nonFiniteForms follow another verb ("can be", "has been").
	nonFiniteForms = wordSet(`be been`)
	// quantifiers give "the same N" a set to range over ("two routes").
	quantifiers = wordSet(`two three four several multiple many all both each every different various`)
	// anaphoricStandards make "the same ... as X" point back ("as before").
	anaphoricStandards = wordSet(`before earlier above previously that this it last there`)
	// discourseNouns are what "the previous/same/above ..." means when it
	// refers to the conversation rather than to a version or a port.
	discourseNouns = wordSet(`answer answers question questions reply replies response responses message
		messages step steps suggestion suggestions command commands example examples one ones turn
		output result results explanation advice`)
	reportingVerbs = wordSet(`said mentioned suggested described shown showed listed gave given asked
		answered explained wrote noted recommended`)
	// runningJul is what "this ..." names when it means the running Jul.
	runningJul = wordSet(`build binary jul release version package installation install instance server
		console`)
)

func (t refToken) end() bool {
	return t.word == "" || strings.ContainsAny(t.word[:1], "?!,;:()")
}

func (t refToken) clauseEnd() bool { return t.end() || in(conjunctions, t.word) }

func (t refToken) finite() bool { return in(finiteVerbs, t.word) }

// lowerCase reports whether t is written as an ordinary word, not a name,
// acronym, version or identifier ("gRPC", "HTTPS", "HTTP/3", "example.com",
// "http_proxy").
func (t refToken) lowerCase() bool {
	return t.text == t.word && !strings.ContainsAny(t.word, "0123456789._/+-")
}

// closedClass reports whether t belongs to a closed word class, which never
// heads a noun phrase or acts as an open-class verb.
func (t refToken) closedClass() bool {
	return in(objectStarts, t.word) || in(determiners, t.word) || in(adverbs, t.word) ||
		in(clauseOpeners, t.word) || in(prepositions, t.word) || t.finite()
}

// sForm reports whether t could be a plural noun or a third-person verb
// ("routes", "matches"). An acronym ("HTTPS"), a possessive ("upstream's") or
// a singular -ss/-us/-is/-as word ("access", "status", "analysis", "alias")
// cannot.
func (t refToken) sForm() bool {
	w := t.word
	if strings.ToUpper(t.text) == t.text || len(w) <= 3 || !strings.HasSuffix(w, "s") {
		return false
	}
	for _, singular := range []string{"ss", "us", "is", "as", "'s"} {
		if strings.HasSuffix(w, singular) {
			return false
		}
	}
	return true
}

// effectiveContext is the carried conversation a question may use. A
// self-contained question uses none, so validation, retrieval, the preview and
// the provider payload all see the same decision.
func effectiveContext(question string, carried Context) Context {
	if !refersBack(question) {
		return Context{}
	}
	return carried
}

// refersBack reports whether a question leans on something said earlier.
func refersBack(question string) bool {
	_, ok := danglingReference(question)
	return ok
}

// danglingReference returns the first word in question that needs an earlier
// turn to resolve, if any.
func danglingReference(question string) (string, bool) {
	q := parseQuestion(question)
	for i, t := range q {
		word, contracted := strings.CutSuffix(t.word, "'s")
		var dangling bool
		switch word {
		case "that":
			dangling = q.thatRefersBack(i, contracted)
		case "this", "these", "those":
			if word == "this" && in(runningJul, q.at(i+1).word) {
				continue
			}
			dangling = !q.standsAlone(i) || !q.hasAntecedent(i)
		case "it", "its", "they", "them":
			if word == "it" && q.dummyIt(i, contracted) {
				continue
			}
			dangling = !q.hasAntecedent(i)
		case "same":
			dangling = q.sameRefersBack(i)
		case "previous", "earlier", "above", "former", "latter":
			dangling = q.discourseReference(i)
		}
		if dangling {
			return word, true
		}
	}
	return "", false
}

// standsAlone reports whether the demonstrative at i is a pronoun ("validate
// that", "is this enabled") rather than a determiner ("that route").
func (q parsedQuestion) standsAlone(i int) bool {
	next := q.at(i + 1)
	return next.end() || next.finite()
}

func (q parsedQuestion) thatRefersBack(i int, contracted bool) bool {
	prev, next := q.at(i-1), q.at(i+1)
	if contracted { // "that's" is a pronoun subject
		return !q.hasAntecedent(i)
	}
	if in(thatConjunctions, prev.word) || in(clauseOpeners, next.word) {
		return false
	}
	if !prev.end() && !in(pointing, prev.word) {
		// After a content word, "that" with its own finite verb is a
		// relative pronoun ("a route that matches every path") or a
		// conjunction ("check that gRPC is enabled").
		// A demonstrative never takes a plural, so an -s word right after
		// "that" is a relative verb when nothing follows it or it takes an
		// object ("a route that matches?", "... that matches /api"). A
		// following common noun makes it a modifier ("that settings
		// file"), and a phrase makes it a subject ("that requests with").
		relative := next.finite() || (next.sForm() && (q.at(i+2).clauseEnd() || q.takesObject(i+1)))
		if relative || q.clauseHasVerb(i+1) {
			return false
		}
	}
	if q.standsAlone(i) {
		return !q.hasAntecedent(i)
	}
	return true // a demonstrative: "that route"
}

// clauseHasVerb reports whether the words from start form a clause with its
// own finite verb, as they must after a conjunction "that". The scan tracks
// the subject's head noun and its number, because a finite verb agrees with
// it:
//
//   - "[requests] with a trailing slash are redirected" and "... reach the
//     upstream" have verbs: a prepositional phrase may separate subject and
//     verb, but nothing inside it is the verb unless it takes an object.
//   - "[route] for HTTPS traffic" and "[route] to have a 5s timeout" do not:
//     the word after "to" is an infinitive or the object of "to", never
//     finite.
//   - "[route] match the upstream" and "[route] have priority" do not: a
//     plural verb cannot agree with a singular head, so "that" is a
//     demonstrative ("make that route match ...").
//   - "[gRPC] and WASM are enabled" coordinates nouns, so "and" stays within
//     the clause and makes the subject plural.
//
// An open-class -s word outside a phrase counts as the verb only with more
// of the clause after it, since it may be a plural noun ("upstream
// retries?").
func (q parsedQuestion) clauseHasVerb(start int) bool {
	head, plural, coordinated, inPhrase := false, false, false, false
	for j := start; ; j++ {
		t := q.at(j)
		if t.clauseEnd() {
			if (t.word == "and" || t.word == "or") && head && q.nominalConjunct(j+1) {
				if !inPhrase {
					coordinated, plural = true, true
				}
				continue
			}
			return false
		}
		switch {
		case j > start && q.at(j-1).word == "to":
			// An infinitive ("to have") or the object of "to": never finite.
		case t.finite():
			if in(nonFiniteForms, t.word) {
				continue
			}
			return agrees(t.word, plural)
		case head && (q.takesObject(j) || in(intransitiveVerbs, t.word)):
			return t.verbAgrees(plural)
		case in(prepositions, t.word):
			inPhrase = true
		case t.closedClass() || inPhrase:
		case t.sForm():
			if head && !plural && (in(stopwords, t.word) || !q.at(j+1).clauseEnd()) {
				return true // "that route matches every path"
			}
			head, plural = true, true // a plural head or a compound ending in one
		case head && t.participle():
			// A participle after the head modifies it ("headers set by the
			// upstream", "requests forwarded to it").
		default:
			head, plural = true, coordinated
		}
	}
}

// takesObject reports whether the open-class word at j is a verb because an
// object follows it directly: a common noun or adjective is not followed by
// a determiner, an object pronoun or a name ("reach the upstream", "set a
// timeout", "test it", "matches /api", "enable HTTP/3").
func (q parsedQuestion) takesObject(j int) bool {
	t := q.at(j)
	next := q.at(j + 1)
	return !t.end() && t.lowerCase() && !t.closedClass() && !strings.HasSuffix(t.word, "ly") &&
		(in(objectStarts, next.word) || (!next.end() && !next.lowerCase()))
}

// verbAgrees reports whether t, known to be a verb, can be finite with a
// subject of the given number: "matches" needs a singular subject, a bare
// "reach" a plural one, and a past form either.
func (t refToken) verbAgrees(plural bool) bool {
	switch {
	case t.sForm():
		return !plural
	case t.participle():
		return true
	default:
		return plural
	}
}

// participle reports whether t could be a past form ("redirected", "set").
func (t refToken) participle() bool {
	return strings.HasSuffix(t.word, "ed") || in(irregularParticiples, t.word)
}

func agrees(auxiliary string, plural bool) bool {
	switch {
	case in(singularAuxiliaries, auxiliary):
		return !plural
	case in(pluralAuxiliaries, auxiliary):
		return plural
	}
	return true // modals and past "had"/"did" agree with either
}

// nominalConjunct reports whether the conjunct starting at k is a noun phrase
// ("HTTP and HTTPS", "routes and upstreams", "the admin API") rather than a
// predicate ("and enable retries", "and set a timeout"). Names, acronyms,
// plurals and words the release documentation uses as nouns are nominal;
// anything taking an object is a verb.
func (q parsedQuestion) nominalConjunct(k int) bool {
	t := q.at(k)
	switch {
	case t.clauseEnd() || q.takesObject(k):
		return false
	case in(determiners, t.word) || !t.lowerCase() || t.sForm():
		return true
	}
	nouns := documentationNouns()
	return in(nouns, t.word) || in(nouns, strings.TrimSuffix(t.word, "s"))
}

// documentationNouns are the words the embedded documentation uses after an
// article, so they move with the release rather than with a curated list.
var documentationNouns = sync.OnceValue(func() map[string]struct{} {
	nouns := make(map[string]struct{})
	c, err := loadCorpus()
	if err != nil {
		return nouns
	}
	for _, topic := range c.ordered {
		prose := codeSpan.ReplaceAllString(topic.Content, " ")
		words := referenceToken.FindAllString(strings.ToLower(prose), -1)
		for n := 1; n < len(words); n++ {
			if in(articles, words[n-1]) {
				nouns[words[n]] = struct{}{}
			}
		}
	}
	return nouns
})

var codeSpan = regexp.MustCompile("(?s)```.*?```|`[^`\n]*`")

// dummyIt recognizes an "it" that stands for what follows rather than for
// anything said earlier: "Is it possible to validate…", "it's safe to…",
// "Is it possible for Jul to…". "Is it supported?", "Is it safe for
// production?" and "Is it configured to accept gRPC?" still refer back.
func (q parsedQuestion) dummyIt(i int, contracted bool) bool {
	j := i + 1
	prev := q.at(i - 1).word
	switch {
	case contracted:
	case q.at(j).word == "is" || q.at(j).word == "was":
		j++
	case prev == "is" || prev == "was" || prev == "isn't" || prev == "wasn't":
	default:
		return false
	}
	predicate := q.at(j)
	if predicate.end() {
		return false
	}
	if p := predicate.word; !in(extrapositionParticiples, p) &&
		(in(irregularParticiples, p) || strings.HasSuffix(p, "ed") || strings.HasSuffix(p, "en")) {
		return false
	}
	switch q.at(j + 1).word {
	case "to", "that", "whether", "if":
		return true
	case "for": // "possible for Jul to reload"
		for k := j + 2; !q.at(k).end(); k++ {
			if q.at(k).word == "to" {
				return true
			}
		}
	}
	return false
}

// hasAntecedent reports whether an earlier clause of the same question names
// something the pronoun at i can stand for: "I set a timeout on an upstream
// but it is ignored", "enable HTTP/3 and test it". Words in the pronoun's own
// clause do not count ("What timeout should I set for it?"), nor does a lone
// verb.
func (q parsedQuestion) hasAntecedent(i int) bool {
	for k := i - 1; k > 0; k-- {
		if q[k].clauseEnd() {
			words := make([]string, k)
			for n := range k {
				words[n] = q[n].word
			}
			return len(tokenize(strings.Join(words, " "))) >= 2
		}
	}
	return false
}

// sameRefersBack decides "same". Like a pronoun it needs a standard of
// comparison: "Is it the same?" and "do the same for upstreams" point back;
// "the same port as the admin API" names its standard; "Can two routes use
// the same port?" and "the same port for HTTP and HTTPS" compare members of a
// set in their own clause. "the same upstream as before" and "the same
// upstream and enable retries" supply neither.
func (q parsedQuestion) sameRefersBack(i int) bool {
	if in(reportingVerbs, q.at(i-1).word) || in(discourseNouns, q.at(i+1).word) {
		return true
	}
	for k := i - 1; !q.at(k).clauseEnd(); k-- {
		t := q.at(k)
		if in(quantifiers, t.word) || (t.sForm() && !in(stopwords, t.word)) {
			return false // "two routes", "Can routes share"
		}
	}
	inPhrase := false
	for k := i + 1; ; k++ {
		t := q.at(k)
		if t.word == "as" {
			return in(anaphoricStandards, q.at(k+1).word) || q.at(k+1).end()
		}
		if in(quantifiers, t.word) || (inPhrase && (t.word == "and" || t.word == "or") && q.nominalConjunct(k+1)) {
			return false // "for all routes", "for HTTP and HTTPS"
		}
		if t.clauseEnd() {
			return true
		}
		if in(prepositions, t.word) {
			inPhrase = true
		}
	}
}

// discourseReference decides previous/earlier/above/former/latter: they point
// at the conversation in "the previous answer", "as mentioned above" or "the
// former", and describe a thing in "the previous version", "above 1024" or
// "earlier releases".
func (q parsedQuestion) discourseReference(i int) bool {
	prev, next := q.at(i-1), q.at(i+1)
	if in(reportingVerbs, prev.word) || in(discourseNouns, next.word) {
		return true
	}
	switch q[i].word {
	case "above", "earlier":
		return false
	case "former", "latter":
		return prev.word == "the"
	}
	return next.end()
}
