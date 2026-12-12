// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"regexp"
	"strings"
)

// Whether a question leans on an earlier turn decides three things: whether a
// fresh session must ask for clarification, whether carried turns are sent,
// and whether carried terms steer retrieval. Getting it wrong either blocks a
// self-contained question or drops a genuine follow-up's context.
//
// The decision is a shallow parse over closed word classes (auxiliaries,
// prepositions, conjunctions, determiners), which do not grow with the
// documentation's vocabulary. Each candidate word is judged by its role in its
// own clause:
//
//   - A clause runs to punctuation or a conjunction. A prepositional phrase
//     may separate a subject from its verb, but nothing inside it is the
//     clause's verb ("requests with a trailing slash are redirected").
//   - "that" is a conjunction or relative pronoun when a finite verb of its
//     own clause follows; otherwise it is a demonstrative ("that route for
//     HTTPS traffic") or a pronoun ("validate that").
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

// presentTense reports whether t could be a third-person verb ("matches",
// "works"). An acronym ("HTTPS") or a possessive ("upstream's") cannot.
func (t refToken) presentTense() bool {
	w := t.word
	return strings.ToUpper(t.text) != t.text && len(w) > 3 && strings.HasSuffix(w, "s") &&
		!strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "'s")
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
			dangling = !(q.standsAlone(i) && q.hasAntecedent(i))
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
		relative := next.finite() || (next.presentTense() && !q.at(i+2).clauseEnd() && !in(prepositions, q.at(i+2).word))
		if relative || q.clauseHasVerb(i+2) {
			return false
		}
	}
	if q.standsAlone(i) {
		return !q.hasAntecedent(i)
	}
	return true // a demonstrative: "that route"
}

// clauseHasVerb reports whether a finite verb follows from i within the same
// clause, outside any prepositional phrase: "[requests] with a trailing slash
// are redirected" has one, "[route] for HTTPS traffic" and "[upstream] with
// health checks enabled" do not. An open-class -s word counts only with more
// of the clause after it, since it may be a plural noun ("upstream retries?").
func (q parsedQuestion) clauseHasVerb(i int) bool {
	inPhrase := false
	for j := i; !q.at(j).clauseEnd(); j++ {
		t := q.at(j)
		switch {
		case t.finite():
			return true
		case in(prepositions, t.word):
			inPhrase = true
		case !inPhrase && t.presentTense() && (in(stopwords, t.word) || !q.at(j+1).clauseEnd()):
			return true
		}
	}
	return false
}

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
		if in(quantifiers, t.word) || (t.presentTense() && !in(stopwords, t.word)) {
			return false // "two routes", "Can routes share"
		}
	}
	inPhrase := false
	for k := i + 1; ; k++ {
		t := q.at(k)
		if t.word == "as" {
			return in(anaphoricStandards, q.at(k+1).word) || q.at(k+1).end()
		}
		if in(quantifiers, t.word) || (inPhrase && t.word == "and" && !q.at(k+1).clauseEnd()) {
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
