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
// self-contained question or drops a genuine follow-up's context, so the
// decision is made per occurrence from the word's grammatical role rather than
// from its mere presence. The role is read from closed word classes
// (auxiliaries, prepositions, subordinators, determiners), which do not grow
// with the documentation's vocabulary.

var referenceToken = regexp.MustCompile(`(?i)[a-z0-9]+(?:'[a-z]+)?(?:[_.\-/+][a-z0-9]+)*|[?!,;:()]`)

func wordSet(words string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, w := range strings.Fields(words) {
		set[w] = struct{}{}
	}
	return set
}

var (
	// finiteVerbs are auxiliaries and copulas. One of them shortly after
	// "that" shows a clause follows.
	finiteVerbs = wordSet(`is are was were am be been do does did has have had can could will would shall
		should may might must isn't aren't wasn't weren't doesn't don't didn't hasn't haven't hadn't
		can't cannot won't wouldn't shouldn't mustn't`)
	// pointingContext precedes a demonstrative or pronoun "that", never a
	// complement clause: auxiliaries ("does that route"), prepositions
	// ("of that"), subordinators and question words ("if that route").
	prepositions = wordSet(`of for in on at with from about by to into onto over under after before without
		via through like than between against across per within upon behind beyond toward towards`)
	pointingContext = union(finiteVerbs, prepositions, wordSet(`if whether when whenever why how what where
		which who whom whose because since while unless until and or but nor then also just only even`))
	// extrapositionParticiples are the participles that, like an adjective,
	// can follow a dummy "it" ("Is it required to restart?"). Other
	// participles describe a thing already discussed ("Is it configured to
	// accept gRPC?").
	extrapositionParticiples = wordSet(`required recommended allowed permitted advised preferred
		discouraged forbidden`)
	// irregularParticiples have no -ed or -en ending.
	irregularParticiples = wordSet(`set put made built meant used run kept sent bound held read shut cut let
		split spread hit found left lost done got`)
	// distributives give "the same N" something within the question to
	// range over ("two routes", "both listeners", "HTTP and HTTPS").
	distributives = wordSet(`two three four several multiple many all both each every different various
		and`)
	// clauseIntroducers make the following "that" a conjunction regardless
	// of what precedes them ("so that", "given that").
	clauseIntroducers = wordSet(`so such now given provided providing assuming except considering`)
	// clauseOpeners cannot follow a demonstrative "that", so "that" before
	// them starts a clause ("that the route is", "that it works").
	clauseOpeners = wordSet(`the a an my your our their his her its this these those every each all no some
		any i we you he she it they there jul it's there's`)
	// discourseNouns are what "the previous/same/above ..." means when it
	// refers to the conversation rather than to a version or a port.
	discourseNouns = wordSet(`answer answers question questions reply replies response responses message
		messages step steps suggestion suggestions command commands example examples one ones turn
		output result results explanation advice`)
	// reportingVerbs make a trailing "above"/"earlier" point at the conversation.
	reportingVerbs = wordSet(`said mentioned suggested described shown showed listed gave given asked
		answered explained wrote noted recommended`)
	// clauseJoiners start a new clause within one question.
	clauseJoiners = wordSet(`and but or so when whenever if because since while after before until though
		although then`)
	// runningJul is what "this ..." names when it means the running Jul.
	runningJul = wordSet(`build binary jul release version package installation install instance server
		console`)
)

func union(sets ...map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{})
	for _, set := range sets {
		for w := range set {
			out[w] = struct{}{}
		}
	}
	return out
}

func in(set map[string]struct{}, word string) bool {
	_, ok := set[word]
	return ok
}

func isBoundary(tok string) bool {
	return tok == "" || strings.ContainsAny(tok[:1], "?!,;:()")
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
	raw := referenceToken.FindAllString(strings.ReplaceAll(question, "’", "'"), -1)
	toks := make([]string, len(raw))
	for i, tok := range raw {
		toks[i] = strings.ToLower(tok)
	}
	at := func(i int) string {
		if i < 0 || i >= len(toks) {
			return ""
		}
		return toks[i]
	}
	for i, tok := range toks {
		word, contracted := strings.CutSuffix(tok, "'s")
		var dangling bool
		switch word {
		case "that":
			dangling = thatRefersBack(toks, raw, i, contracted)
		case "this", "these", "those":
			if word == "this" && in(runningJul, at(i+1)) {
				continue
			}
			dangling = !(standsAlone(at(i+1)) && hasAntecedent(toks[:i]))
		case "it", "its", "they", "them":
			if word == "it" && dummyIt(toks, i, contracted) {
				continue
			}
			dangling = !hasAntecedent(toks[:i])
		case "same", "previous", "earlier", "above", "former", "latter":
			dangling = discourseReference(toks, raw, i)
		}
		if dangling {
			return word, true
		}
	}
	return "", false
}

// standsAlone reports whether a demonstrative is used as a pronoun ("validate
// that?", "is this enabled") rather than before a noun ("that route").
func standsAlone(next string) bool {
	return isBoundary(next) || in(finiteVerbs, next)
}

func thatRefersBack(toks, raw []string, i int, contracted bool) bool {
	prev, next := "", ""
	if i > 0 {
		prev = toks[i-1]
	}
	if i+1 < len(toks) {
		next = toks[i+1]
	}
	if contracted {
		// "that's" is a pronoun subject.
		return !hasAntecedent(toks[:i])
	}
	if in(clauseIntroducers, prev) || in(clauseOpeners, next) {
		return false
	}
	afterContent := prev != "" && !isBoundary(prev) && !in(pointingContext, prev)
	if afterContent {
		// A relative pronoun ("a route that is first") or a complement clause
		// ("check that gRPC is enabled", "be sure that HTTP/3 works") has its
		// subject and verb in the question itself.
		relative := in(finiteVerbs, next) ||
			(presentTense(raw[i+1]) && i+2 < len(toks) && !isBoundary(toks[i+2]) && !in(prepositions, toks[i+2]))
		if relative || startsClause(toks[i+1:], raw[i+1:]) {
			return false
		}
	}
	if standsAlone(next) {
		return !hasAntecedent(toks[:i])
	}
	// A determiner: "that route" names something from an earlier turn.
	return true
}

// startsClause reports whether toks opens with a short subject followed by a
// finite verb: "retries are", "gRPC is", "HTTP/3 works", "route matches /api".
// A possessive ("upstream's retries"), a trailing plural ("upstream
// retries?") or a noun followed by a preposition ("that route for HTTPS
// traffic", "that upstream with health checks") is a noun phrase: a clause's
// subject is followed by its verb before any prepositional phrase.
func startsClause(toks, raw []string) bool {
	for j := 0; j < len(toks) && j <= 4; j++ {
		tok := toks[j]
		if isBoundary(tok) || strings.HasSuffix(tok, "'s") || in(prepositions, tok) {
			return false
		}
		if j == 0 {
			continue
		}
		if in(finiteVerbs, tok) {
			return true
		}
		if presentTense(raw[j]) && (in(stopwords, tok) || (j+1 < len(toks) && !isBoundary(toks[j+1]))) {
			return true
		}
	}
	return false
}

// presentTense reports whether tok could be a third-person verb. Words that
// are also plural nouns are only accepted with more of the clause after them,
// and an acronym ("HTTPS", "TLS") is never a verb.
func presentTense(tok string) bool {
	if strings.ToUpper(tok) == tok {
		return false
	}
	tok = strings.ToLower(tok)
	// A possessive ("upstream's") is a noun phrase.
	return len(tok) > 3 && strings.HasSuffix(tok, "s") && !strings.HasSuffix(tok, "ss") &&
		!strings.HasSuffix(tok, "'s")
}

// dummyIt recognizes an "it" that stands for what follows rather than for
// anything said earlier: "Is it possible to validate…", "it's safe to…",
// "Is it possible for Jul to…". "Is it supported?" and "Is it enabled for
// routes?" still refer back.
func dummyIt(toks []string, i int, contracted bool) bool {
	j := i + 1
	switch {
	case contracted: // "it's ADJ ..."
	case j < len(toks) && (toks[j] == "is" || toks[j] == "was"):
		j++
	case i > 0 && (toks[i-1] == "is" || toks[i-1] == "was" || toks[i-1] == "isn't" || toks[i-1] == "wasn't"):
	default:
		return false
	}
	if j+1 >= len(toks) || isBoundary(toks[j]) {
		return false
	}
	if predicate := toks[j]; !in(extrapositionParticiples, predicate) &&
		(in(irregularParticiples, predicate) || strings.HasSuffix(predicate, "ed") || strings.HasSuffix(predicate, "en")) {
		// "Is it configured to…" asks about a thing, not about an action.
		return false
	}
	switch toks[j+1] {
	case "to", "that", "whether", "if":
		return true
	case "for":
		for _, tok := range toks[j+2:] {
			if isBoundary(tok) {
				return false
			}
			if tok == "to" {
				return true
			}
		}
	}
	return false
}

// hasAntecedent reports whether an earlier clause of the same question names
// something a pronoun can stand for: "I set a timeout on an upstream but it is
// ignored", "enable HTTP/3 and test it". Words in the pronoun's own clause do
// not count ("What timeout should I set for it?"), nor does a lone verb.
func hasAntecedent(before []string) bool {
	for k := len(before) - 1; k > 0; k-- {
		if isBoundary(before[k]) || in(clauseJoiners, before[k]) {
			return len(tokenize(strings.Join(before[:k], " "))) >= 2
		}
	}
	return false
}

// discourseReference reports whether same/previous/earlier/above/former/latter
// points at the conversation ("the previous answer", "as mentioned above",
// "the same?") rather than describing a thing ("the previous version", "the
// same port", "above 1000").
func discourseReference(toks, raw []string, i int) bool {
	prev, next := "", ""
	if i > 0 {
		prev = toks[i-1]
	}
	if i+1 < len(toks) {
		next = toks[i+1]
	}
	if in(reportingVerbs, prev) {
		return true
	}
	switch toks[i] {
	case "above", "earlier":
		// "above 1000" and "earlier releases" describe things.
		return in(discourseNouns, next)
	case "former", "latter":
		// As nouns ("the former") they always point at earlier options.
		if prev == "the" {
			return true
		}
	case "same":
		// "do the same for upstreams" repeats an earlier step.
		if prev == "the" && next == "for" {
			return true
		}
		if !isBoundary(next) && !in(discourseNouns, next) {
			// "the same N" means the N already discussed unless the
			// question gives it a set to range over: "Can two routes use
			// the same port?", "the same port for HTTP and HTTPS", "the
			// same port as the admin API".
			for j, tok := range toks {
				if j != i && (in(distributives, tok) || (j == i+2 && tok == "as")) {
					return false
				}
				// An earlier plural: "Can routes share the same port?"
				if j < i && presentTense(raw[j]) && !in(stopwords, tok) {
					return false
				}
			}
			return true
		}
	}
	return isBoundary(next) || in(discourseNouns, next)
}
