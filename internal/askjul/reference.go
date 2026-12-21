// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"regexp"
	"strings"
)

// Whether a question leans on an earlier turn decides whether carried turns
// are used (validation, retrieval, the preview and the provider payload) and
// whether a fresh session asks for clarification. No grammar of English is
// complete, so the decision is built to fail safe rather than to be perfect:
//
//   - A question is self-contained (referenceNone) only when a closed-class
//     rule proves that no reference word in it points back: a complement or
//     relative "that", a dummy "it", "this build", "the same N" with its own
//     standard of comparison, or "previous"/"earlier"/"above" describing a
//     version or a number.
//   - Every other reference keeps the carried turns. The operator sees them in
//     the preview and can remove them, so a misread self-contained question
//     costs at most a visible, removable turn, never a lost follow-up.
//   - A fresh session asks for clarification only for a bare reference with
//     nothing of its own to look up ("validate that", "Is it supported?",
//     "as before"). A reference with content ("that route", "the same
//     upstream for WebSocket", "Does it make sense to enable retries?", a
//     pronoun with a possible antecedent earlier in the question) is looked
//     up, and asks only when nothing in the documentation matches.
//
// The rules use closed word classes (auxiliaries, prepositions, conjunctions,
// determiners, clause-taking predicates), so they do not grow with the
// documentation's vocabulary. Lookahead past either end of the question yields
// an end marker, so no rule can index out of range.

// A leading "/" keeps a path ("/api") an identifier rather than a word. A "."
// inside an identifier ("example.com") belongs to it; any other "." ends a
// sentence.
var pausedQuestion = regexp.MustCompile(`(?i)(?:\.\.\.|…)\s*\b(how|what|why|where|when|which|who|can|could|is|are|does|do|should|will)\b`)

var referenceToken = regexp.MustCompile(`(?i)/?[a-z0-9]+(?:'[a-z]+)?(?:[_.\-/+][a-z0-9]+)*|[?!,;:().]`)

type refToken struct {
	text string // as written, for telling acronyms from verbs
	word string // lower case
}

type parsedQuestion []refToken

func parseQuestion(question string) parsedQuestion {
	question = strings.NewReplacer("’", "'", "—", " ; ", "–", " ; ", " - ", " ; ").Replace(question)
	// An ellipsis before a new question ("TLS... how do I enable it?") ends a
	// topic like a dash; elsewhere it marks a pause, not the end of a
	// sentence ("check that... the config is valid").
	question = pausedQuestion.ReplaceAllString(question, " ; $1")
	question = strings.NewReplacer("…", " ", "...", " ").Replace(question)
	raw := referenceToken.FindAllString(question, -1)
	// Case tells a name or acronym from a word only when the writer used
	// it. A question written all in capitals ("HOW DO I VALIDATE THAT?") is
	// read as ordinary words.
	shouted := strings.ToUpper(question) == question && len(raw) >= 3
	q := make(parsedQuestion, len(raw))
	for i, text := range raw {
		word := strings.ToLower(text)
		if shouted {
			text = word
		}
		q[i] = refToken{text: text, word: word}
	}
	return q.withoutParentheticals().withoutAcknowledgements()
}

// withoutAcknowledgements drops leading sentences that only acknowledge the
// last answer ("Got it.", "Makes sense -", "That worked, thanks."). They say
// nothing about the question, so their "it" or "that" is not a reference
// and their words are not a topic.
func (q parsedQuestion) withoutAcknowledgements() parsedQuestion {
	for {
		k := 0
		for k < len(q) && !q[k].end() {
			if !in(acknowledgements, q[k].word) {
				return q
			}
			k++
		}
		rest := k
		for rest < len(q) && q[rest].end() {
			rest++
		}
		if k == 0 || k == len(q) || rest == len(q) {
			return q
		}
		q = q[rest:]
	}
}

// withoutParentheticals drops a prepositional phrase set off by commas inside
// a clause ("Is it possible, in production, to reload Jul?"), which neither
// refers back nor ends the clause around it.
func (q parsedQuestion) withoutParentheticals() parsedQuestion {
	out := make(parsedQuestion, 0, len(q))
	for i := 0; i < len(q); i++ {
		if opener := q.at(i + 1).word; q[i].word == "," && i > 0 &&
			(in(prepositions, opener) || in(subordinators, opener) || opener == "when" || opener == "given") {
			if j := q.parentheticalEnd(i + 1); j > 0 {
				i = j
				continue
			}
		}
		out = append(out, q[i])
	}
	return out
}

// parentheticalEnd returns the closing comma of a short phrase that starts at
// start, or 0. A prepositional phrase has no verb ("in production"); a
// subordinate clause may have one ("if the upstream is down"). Neither may
// point back ("for that upstream", "for both", "like you said").
func (q parsedQuestion) parentheticalEnd(start int) int {
	clause := in(subordinators, q.at(start).word) || q.at(start).word == "when"
	limit := start + 4
	if clause {
		limit = start + 6
	}
	for j := start + 1; j <= limit; j++ {
		t := q.at(j)
		switch {
		case t.word == ",":
			return j
		case t.end() || (t.finite() && !clause) || in(conjunctions, t.word) || in(whWords, t.word) ||
			in(referenceWords, t.word) || in(conversationWords, t.word) || in(subjectPronouns, t.word) ||
			in(reportingVerbs, t.word) || in(quantifiers, t.word) || t.word == "either" || t.word == "neither":
			return 0
		}
	}
	return 0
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
		via through like than between against across per within upon behind beyond toward towards besides
		during`)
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
	// adverbs may sit between a verb and its object ("only the", "also the").
	adverbs = wordSet(`not only also just even still always never all both exactly really already then
		up down out off back actually ever generally usually optionally`)
	// wordsBeforeNouns end a backward scan for a relative clause's noun.
	wordsBeforeNouns = wordSet(`the a an any no every each some another one`)
	// whWords open a question clause before its auxiliary.
	whWords = wordSet(`how what why where when which who whom whose`)
	// subjectPronouns make an object-less reporting verb point back ("the
	// upstream you suggested", "what I asked").
	subjectPronouns = wordSet(`you i we`)
	// clauseTakers are predicates that take a "that" clause ("check that",
	// "be sure that"). They also take objects ("check that route"), so the
	// clause still needs a verb of its own.
	clauseTakers = wordSet(`check checks checked checking verify verifies verified verifying confirm confirms
		confirmed ensure ensures ensured test tests tested prove proves know knows tell tells see sees show shows
		mean means meaning say says said think assume expect guarantee sure true possible likely certain clear
		fact note notice warn warns state states require requires required recommend recommends recommended
		document documents documented`)
	relativePronouns = wordSet(`that which who whom whose`)
	// intransitiveVerbs commonly end a clause without an object ("that
	// redirects to HTTPS work").
	intransitiveVerbs = wordSet(`work works happen happens fail fails succeed succeeds apply applies exist
		exists run runs reload reloads restart restarts proceed proceeds continue continues retry retries`)
	// continuations open a question that continues an earlier one.
	continuations = wordSet(`and but also or plus`)
	// standardMarkers precede a point of comparison or origin ("as before",
	// "from before").
	standardMarkers = wordSet(`as from than like since`)
	// copulas link a dummy "it" to its predicate.
	copulas = wordSet(`is was be been isn't wasn't`)
	// linkingVerbs act as a copula for a dummy "it" ("Does it seem possible
	// to…").
	linkingVerbs = wordSet(`seem seems seemed appear appears appeared`)
	// particles complete a phrasal verb ("turn on", "set up").
	particles = wordSet(`on off up down out in back over`)
	// complementizers open the clause a dummy "it" stands for.
	complementizers = wordSet(`that whether if`)
	// clauseQuantifiers may open a complement clause's subject ("verify that
	// only admins can reload", "check that both listeners are up").
	clauseQuantifiers = wordSet(`only both just`)
	// nonFiniteForms follow another verb ("can be", "has been").
	nonFiniteForms = wordSet(`be been`)
	// quantifiers give "the same N" a set to range over ("two routes").
	quantifiers = wordSet(`two three four several multiple many all both each every different various`)
	// anaphoricStandards make "the same ... as X" point back ("as before").
	anaphoricStandards = wordSet(`before earlier above previously that this it last there you i we
		mentioned suggested said described shown discussed`)
	// discourseNouns are what "the previous/same/above ..." means when it
	// refers to the conversation rather than to a version or a port.
	// temporalLinks join a clause to the one before it ("renew a certificate
	// before it expires"), so a pronoun after them can point at that clause.
	temporalLinks  = wordSet(`before after until once since`)
	discourseNouns = wordSet(`answer answers question questions reply replies response responses message
		messages step steps suggestion suggestions command commands example examples one ones turn
		output result results explanation advice details detail info information help`)
	// speechVerbs report what was said; after "you" the clause they take is
	// the earlier answer.
	speechVerbs = wordSet(`say said says saying mention mentioned mentioning mean meant meaning
		suggest suggested suggesting claim claimed claiming write wrote state stated stating imply implied implying`)
	reportingVerbs = wordSet(`said mentioned suggested described shown showed listed gave given asked
		answered explained wrote noted recommended discussed mean meant`)
	referenceWords = wordSet(`that this these those it they them its same previous earlier above former
		latter again before other one ones what how about and but also or plus else anything something`)
	// conversationWords are about the exchange, not the documentation: fillers
	// ("ok", "hmm"), requests to say more ("elaborate", "an example") and
	// choices between earlier suggestions ("another way", "the first one").
	// Like reference words, they give a question nothing of its own to look up.
	conversationWords = wordSet(`ok okay hmm hm wait exactly please thanks thank cool great perfect alright
		right sure yes yeah so then elaborate clarify explain expand mean meant example examples another
		alternative alternatives option options way ways next otherwise instead more detail details give
		first second third last pick choose prefer suggestion suggestions recommend recommends recommendation
		recommendations suggest suggests advise propose better best worse worst faster fastest slower
		slowest safer safest simpler simplest easier easiest preferable`)
	// choiceWords ask to choose among options ("Which is better?", "Which
	// should I use?", "Which runs first?").
	choiceWords = wordSet(`better best worse worst faster fastest slower slowest safer safest simpler
		simplest easier easiest preferable preferred more less most least first last wins win use pick
		choose prefer recommend go`)
	// choiceNouns are what an ordinal picks among earlier suggestions ("the
	// second option", "the last step").
	choiceNouns = wordSet(`option options approach approaches method methods solution solutions way ways
		alternative alternatives command commands step steps suggestion suggestions example examples answer
		answers one ones`)
	// subjectAdjectives describe what "it" is ("Is it able to…", "Is it fast
	// enough to…"), so "it" there is the thing discussed, not a dummy.
	subjectAdjectives = wordSet(`able unable ready capable fast quick slow enough free willing designed meant
		supposed going smart`)
	// subordinators open a clause that cannot stand as a question alone
	// ("Even if TLS is disabled?", "Unless I restart?").
	subordinators = wordSet(`if unless because while once until whenever although though`)
	// objectPronouns may stand between a verb and its "that" clause ("warn me
	// that a certificate expires").
	objectPronouns = wordSet(`me us him them`)
	// acknowledgements make up a sentence that only answers the last reply.
	acknowledgements = wordSet(`got it makes sense understood noted good point interesting gotcha ah oh sorry
		fair enough agreed ok okay thanks thank you cool great perfect alright right sure hmm hm wait yes
		yeah fine nice awesome excellent that worked works helped helps did the trick quick question
		follow-up followup one more well i see`)
	// leadIns may precede a continuation ("OK, and for upstreams?").
	leadIns = wordSet(`ok okay thanks thank you cool great perfect alright right sure hmm hm wait yes yeah
		fine got it nice`)
	// ordinals pick one of several earlier suggestions ("the first one").
	ordinals = wordSet(`first second third last other`)
	// describedThings are what "previous", "earlier" or "above" describe when
	// they do not point at the conversation ("the previous version").
	describedThings = wordSet(`version versions release releases build builds package packages binary
		binaries revision revisions reloads restarts deploys deployments than jul`)
	// runningJul is what "this ..." names when it means the running Jul.
	runningJul = wordSet(`build binary jul release version package installation install instance server
		console`)
)

func (t refToken) end() bool {
	return t.word == "" || strings.ContainsAny(t.word[:1], "?!,;:().")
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

// referenceKind is what a question's reference to earlier turns requires.
type referenceKind int

const (
	// referenceNone: provably self-contained; carried turns are dropped.
	referenceNone referenceKind = iota
	// referenceWithContent names what it refers to ("that route", "the same
	// upstream for WebSocket"). Carried turns are kept and shown in the
	// preview; a fresh session looks the content up and asks for
	// clarification only if the documentation has nothing on it.
	referenceWithContent
	// referenceBare has nothing of its own to look up ("validate that", "Is
	// it supported?", "as before"); a fresh session asks for clarification.
	referenceBare
)

// effectiveContext is the carried conversation a question may use. A
// self-contained question uses none, so validation, retrieval, the preview and
// the provider payload all see the same decision.
func effectiveContext(question string, carried Context) Context {
	if !refersBack(question) {
		return Context{}
	}
	return carried
}

// refersBack reports whether a question may lean on something said earlier.
func refersBack(question string) bool {
	_, kind := classifyReference(question)
	return kind != referenceNone
}

// classifyReference returns the strongest reference in question and the word
// that makes it: a bare reference outranks one with content.
func classifyReference(question string) (string, referenceKind) {
	q := parseQuestion(question)
	word, kind := "", referenceNone
	// An elliptical question continues an earlier one: "And for upstreams?",
	// "What about TLS?", "How about the listener?".
	start := q.leadIn()
	// "So"/"Then" before a statement draws a conclusion from earlier ("So the
	// exact route wins?", "So TLS is required?"); before a question it
	// continues one unless the question names Jul, defines a term, or names
	// two things to look up ("So what should I set?" keeps, "So how do I add
	// a route?" stands alone).
	if first, second := q.at(start).word, q.at(start+1).word; in(continuations, first) ||
		((first == "what" || first == "how") && second == "about") ||
		((first == "so" || first == "then") && !q.at(start+1).end() &&
			((!in(whWords, second) && !q.at(start+1).finite()) ||
				(!q.namesJul() && !q.definition(start+1) && q.lookupWords(start+1) < 2))) {
		word, kind = first, referenceWithContent
		if !q.ownContent(-1) {
			kind = referenceBare
		}
	}
	for i, t := range q {
		w, contracted := strings.CutSuffix(t.word, "'s")
		var k referenceKind
		switch w {
		case "that":
			k = q.thatReference(i, contracted)
		case "this", "these", "those":
			switch {
			case w == "this" && in(runningJul, q.at(i+1).word):
			case q.cataphoric(i):
				// "Which of these is faster: HTTP/2 or HTTP/3?"
			case !q.standsAlone(i):
				k = referenceWithContent
			default:
				k = q.pronounReference(i)
			}
		case "it":
			switch {
			case q.dummyIt(i, contracted):
			case q.antecedent(i) == antecedentNamed:
				// "I upgraded Jul and now it fails to start"
			case q.extraposed(i):
				k = referenceWithContent // "Does it make sense to enable retries?"
			default:
				k = q.pronounReference(i)
			}
		case "they", "them":
			k = q.pronounReference(i)
		case "both", "each", "either", "neither":
			// Standing alone they range over options already given: "Can I
			// set a timeout for each?", "Do both need TLS?".
			// "Do both need TLS?"; not "Do both routes need TLS?".
			if n, a := q.at(i+1), q.at(i+2); n.end() || n.finite() ||
				(q.at(i-1).finite() && n.lowerCase() && !n.closedClass() &&
					(a.end() || in(objectStarts, a.word) || !a.lowerCase())) {
				k = referenceWithContent
				if !q.ownContent(i) {
					k = referenceBare
				}
			}
		case "one", "ones":
			// "Which one should I pick?", "the first one", "a different one",
			// "the old ones"; not "one route" or "Which one of the listeners".
			prev, next := q.at(i-1), q.at(i+1)
			pronoun := !q.plainNoun(i+1) || q.at(i+2).clauseEnd()
			// "a broader route win over an exact one" names its noun.
			described := !prev.closedClass() && prev.lowerCase() && !prev.end() && !prev.numeral() &&
				in(determiners, q.at(i-2).word) && !q.nounBefore(i-2)
			if ((prev.word == "which" || in(ordinals, prev.word)) && next.clauseEnd() ||
				(prev.word == "which" && pronoun) || (described && pronoun)) && !q.namesOptions(i) {
				k = referenceWithContent
				if !q.ownContent(i) {
					k = referenceBare
				}
			}
		case "first", "second", "third", "last":
			// "the second option", "Can you repeat the last step?"; not "the
			// first step to set up TLS" or "the last request".
			if q.at(i-1).word == "the" && in(choiceNouns, q.at(i+1).word) && q.at(i+1).word != "one" &&
				q.at(i+1).word != "ones" && q.at(i+2).word != "to" && q.at(i+2).word != "of" &&
				(!in(prepositions, q.at(i+2).word) || !in(determiners, q.at(i+3).word) ||
					in(discourseNouns, q.at(i+4).word) || in(choiceNouns, q.at(i+4).word) || q.at(i+4).word == "list") {
				// "the first option in the reload menu" is located, not chosen;
				// "the first approach in the list" is still chosen.
				k = referenceWithContent
				if !q.ownContent(i) {
					k = referenceBare
				}
			}
		case "which":
			// A choice with no options named: "Which is better?", "Which
			// should I use?", "Which runs first?".
			if next := q.at(i + 1); (next.finite() || (next.sForm() && next.lowerCase())) &&
				q.choice(i) && !q.namesOptions(i) {
				k = referenceWithContent
				if !q.ownContent(i) {
					k = referenceBare
				}
			}
		case "your":
			// "Your suggestion doesn't work", "your example".
			if in(discourseNouns, q.at(i+1).word) || in(conversationWords, q.at(i+1).word) {
				k = referenceWithContent
				if !q.ownContent(-1) {
					k = referenceBare
				}
			}
		case "its", "their":
			// A subject named earlier in the question binds the possessive
			// ("How does Jul pick its listener?", "requests … keep their
			// headers"); "What is its default?" points back.
			k = referenceWithContent
			if q.subjectNamed(i) || q.antecedent(i) == antecedentNamed || (w == "their" && q.earlierPlural(i)) ||
				(q.at(i+1).word == "own" && q.quantified(i)) {
				k = referenceNone
			}
		case "same":
			k = q.sameReference(i)
		case "previous", "earlier", "above", "former", "latter", "again":
			k = q.discourseReference(i)
		case "before":
			// "the route from before", "as before", "the one we used before?";
			// otherwise a preposition or conjunction ("before reloading").
			if in(standardMarkers, q.at(i-1).word) || q.at(i+1).end() {
				k = q.discourseReference(i)
			}
		case "instead":
			// "Should I reload instead?" replaces something said earlier;
			// "instead of nginx" names it, and "Why does Jul return 502
			// instead?" describes what Jul does.
			if verbless, _ := q.fragment(); q.at(i+1).clauseEnd() && (verbless || q.operatorChoice()) {
				k = referenceWithContent
				if !q.ownContent(-1) {
					k = referenceBare
				}
			}
		case "else":
			// "What else should I configure?", "Anything else?"
			k = referenceWithContent
			switch {
			case q.at(i-1).word == "everything":
				k = referenceNone // "route everything else to the default upstream"
			case !q.ownContent(-1):
				k = referenceBare
			case q.namesStandard(i):
				// "What else can Jul do besides proxying?" names what "else"
				// excludes; "What else do I need for TLS?" excludes what was
				// said, so it keeps the context.
				k = referenceNone
			}
		case "other":
			// "the other one", "the other route"; "other routes" is general.
			if q.at(i-1).word == "the" {
				k = referenceWithContent
				if n := q.at(i + 1); n.clauseEnd() || n.word == "one" || n.word == "ones" {
					k = referenceBare
				}
			}
		default:
			// "the upstream you suggested", "What did you mean by shadowed?";
			// not "I wrote a rule", whose object is new.
			if in(reportingVerbs, w) && in(subjectPronouns, q.at(i-1).word) && !q.takesObject(i) &&
				!in(objectStarts, q.at(i+1).word) && (q.at(i-1).word == "you" || !in(wordsBeforeNouns, q.at(i+1).word)) {
				k = referenceWithContent
			}
		}
		if k > kind {
			word, kind = w, k
		}
	}
	// A question with nothing of its own to look up ("Why?", "How?",
	// "Anything else?") can only continue an earlier one.
	if kind == referenceNone && len(q) > 0 && (!q.ownContent(-1) || q.elliptical()) && !q.namesJul() {
		return "", referenceBare
	}
	// A fragment that opens with a preposition and has no verb ("With
	// TLS?", "On Windows?", "Without restarting?") continues an earlier
	// question.
	if kind != referenceNone {
		return word, kind
	}
	f := start
	for in(adverbs, q.at(f).word) {
		f++ // "Even with HTTP/2?", "Only for /api?", "Just the admin API?"
	}
	t, n := q.at(f), q.at(f+1)
	switch verbless, words := q.fragment(); {
	case (in(subordinators, t.word) || (t.word == "when" && !n.finite() && !n.end())) && q.subordinateOnly(f):
		return t.word, referenceWithContent // "Even if TLS is disabled?", "When using HTTP/3?"
	case !verbless:
	case (in(prepositions, t.word) || (t.word == "instead" && n.word == "of") || (t.word == "because" && n.word == "of") ||
		(t.word == "due" && n.word == "to")) && words <= 12:
		return t.word, referenceWithContent // "Instead of a prefix route?", "Through the Console or the CLI?"
	case f > start && in(determiners, t.word) && words <= 5:
		return t.word, referenceWithContent // "Just the admin API?"
	case f == start && t.ingForm() && q.objectThenEnd(f+1):
		return t.word, referenceWithContent // "Using TOML?", "Using a prefix route?"
	}
	return word, kind
}

// leadIn returns where a question starts after an acknowledgement ("OK,",
// "Thanks.", "Great!").
func (q parsedQuestion) leadIn() int {
	k := 0
	for in(leadIns, q.at(k).word) {
		k++
	}
	if k == 0 {
		return 0
	}
	for q.at(k).end() && q.at(k).word != "" && q.at(k).word != "?" {
		k++
	}
	return k
}

// cataphoric reports whether "this/these" points ahead to a list after a
// colon in its own sentence ("Which of these is faster: HTTP/2 or HTTP/3?").
func (q parsedQuestion) cataphoric(i int) bool {
	for k := i + 1; k < len(q); k++ {
		switch q[k].word {
		case ":":
			return q.ownContent(i) && !q.at(k+1).end()
		case "?", "!", ".":
			return false
		}
	}
	return false
}

// namesStandard reports whether the clause after "else" at i names what it
// excludes: "besides proxying", "other than TLS", "except routes".
func (q parsedQuestion) namesStandard(i int) bool {
	for k := i + 1; !q.at(k).end(); k++ {
		switch w := q.at(k).word; {
		case w == "besides" || w == "except" || (w == "than" && q.at(k-1).word == "other") ||
			(w == "from" && q.at(k-1).word == "apart"):
			n := q.at(k + 1)
			return !n.end() && !in(referenceWords, n.word)
		}
	}
	return false
}

// namesJul reports whether the question names Jul itself ("What is Jul?").
func (q parsedQuestion) namesJul() bool {
	for _, t := range q {
		if t.word == "jul" {
			return true
		}
	}
	return false
}

// fragment reports whether the question is a phrase with no verb (no
// auxiliary, and no open-class word that takes an object), and how many words
// it has.
func (q parsedQuestion) fragment() (bool, int) {
	words := 0
	for k, t := range q {
		if t.end() {
			continue
		}
		words++
		// A leading -ing verb heads the fragment ("Using TOML?").
		// "Instead of restarting the whole server?" keeps a gerund object.
		object := q.takesObject(k) && !in(determiners, q.at(k-1).word) && (words != 1 || !t.ingForm()) &&
			(!t.ingForm() || !in(prepositions, q.at(k-1).word))
		if t.finite() || object || in(whWords, t.word) ||
			in(subjectPronouns, t.word) {
			return false, words
		}
	}
	return true, words
}

// ellipticalQuestion reports whether question names nothing to look up
// beyond generic verbs and conversation words ("What should I change?",
// "Which is better?"), so only an earlier turn can say what it is about.
func ellipticalQuestion(question string) bool { return parseQuestion(question).elliptical() }

func (q parsedQuestion) elliptical() bool {
	return len(q) > 0 && !q.namesJul() && q.lookupWords(0) == 0
}

// genericVerbs say too little to name a topic after "so" or "then" ("So
// what should I set?", "So why does the reload fail?").
var genericVerbs = wordSet(`do does did doing set sets change changes need needs use uses be is are was were
	have has get gets make makes fail fails work works happen happens break breaks go goes`)

// howQuantifiers turn "how" into a question about amount or manner rather
// than a topic ("how long", "how many", "how often").
var howQuantifiers = wordSet(`long many much often far big large small soon fast slow come about`)

// lookupWords counts the words from k on that name something to look up.
func (q parsedQuestion) lookupWords(k int) int {
	n := 0
	for j := k; j < len(q); j++ {
		// "how long", "how many" ask the question rather than name a topic;
		// "how HTTP/3 works" names one.
		if t := q[j]; !t.end() && (q.at(j-1).word != "how" || !in(howQuantifiers, t.word)) &&
			!in(referenceWords, t.word) && !in(conversationWords, t.word) &&
			!in(genericVerbs, t.word) && len(tokenize(t.word)) > 0 {
			n++
		}
	}
	return n
}

// definition reports whether the question at k asks what a term is, without
// pointing at one already discussed: "what is a route?", "what is HTTP/3?";
// not "what is the default?".
func (q parsedQuestion) definition(k int) bool {
	if q.at(k).word != "what" || (q.at(k+1).word != "is" && q.at(k+1).word != "are") {
		return false
	}
	n := q.at(k + 2)
	return !n.end() && n.word != "the" && !in(referenceWords, n.word) && !in(subjectPronouns, n.word)
}

// operatorChoice reports whether the question weighs a choice for the
// operator ("Should I reload instead?", "Is HTTP/2 better instead?") rather
// than describing what Jul or a route does.
func (q parsedQuestion) operatorChoice() bool {
	for k, t := range q {
		// "Why not use a prefix route instead?", "What if I reload instead?"
		if in(subjectPronouns, t.word) || in(wordSet(`better best worse prefer preferable recommend recommended
			suggest suggested safer faster`), t.word) ||
			(t.word == "why" && q.at(k+1).word == "not") || (t.word == "what" && q.at(k+1).word == "if") {
			return true
		}
	}
	return false
}

// subordinateOnly reports whether the question is a lone subordinate clause
// opened at f ("Even if TLS is disabled?", "While the reload is running?"),
// with no main clause after it: no clause break followed by more words, no
// question word, and no auxiliary inverted before a subject ("If I enable
// HTTP/3 do I need TLS?").
func (q parsedQuestion) subordinateOnly(f int) bool {
	for k := f + 1; k < len(q); k++ {
		t, next := q[k], q.at(k+1)
		switch {
		case in(whWords, t.word):
			return false
		case t.end() && t.word != "?" && t.word != "!" && t.word != "." && !next.end():
			return false
		case t.finite() && (in(clauseOpeners, next.word) || (!next.lowerCase() && !next.end())):
			return false
		}
	}
	return true
}

// objectThenEnd reports whether a short object ends the question at k: a
// name ("TOML") or a determiner and up to two words ("a prefix route").
func (q parsedQuestion) objectThenEnd(k int) bool {
	t := q.at(k)
	switch {
	case !t.end() && !t.lowerCase():
		return q.at(k + 1).end()
	case in(determiners, t.word):
		for j := k + 1; j <= k+3; j++ {
			switch u := q.at(j); {
			case u.end():
				return j > k+1
			case u.closedClass():
				return false
			}
		}
	}
	return false
}

// namesOptions reports whether the choice at i names what it chooses among:
// "Which one of the listeners", "between HTTP/2 and HTTP/3", "HTTP/2 or
// HTTP/3".
func (q parsedQuestion) namesOptions(i int) bool {
	if q.at(i+1).word == "of" && !in(referenceWords, q.at(i+2).word) && !q.at(i+2).end() {
		n := q.at(i + 2)
		return !in(determiners, n.word) || !in(referenceWords, q.at(i+3).word)
	}
	listed := false // after a comma or colon: "Which is faster, gzip or brotli?"
	for k := i + 1; k < len(q); k++ {
		left, right := q.at(k-1), q.at(k+1)
		option := !left.end() && (!left.closedClass() || left.word == "jul") && !right.end() &&
			(!right.closedClass() || right.word == "jul" || in(determiners, right.word))
		switch w := q[k].word; {
		case w == "between" || w == "among":
			return true
		case w == "," || w == ":":
			listed = true
		case (w == "or" || w == "vs" || w == "versus") &&
			((q.plainNoun(k-1) && q.plainNoun(k+1)) || (listed && option)):
			return true
		case w == "and" && option && in(determiners, right.word) && q.determinedBefore(k):
			return true // "if a route and a location both set a timeout"
		}
	}
	return false
}

// determinedBefore reports whether the word before k closes a noun phrase a
// determiner opens ("a route", "the upstream timeout").
func (q parsedQuestion) determinedBefore(k int) bool {
	return in(determiners, q.at(k-2).word) || (in(determiners, q.at(k-3).word) && !q.at(k-2).closedClass())
}

// choice reports whether the clause after "which" at i asks for a choice
// ("is better", "should I use", "runs first").
func (q parsedQuestion) choice(i int) bool {
	for k := i + 1; !q.at(k).end(); k++ {
		// "the best way to expose metrics" names its own noun.
		if n := q.at(k + 1); in(choiceWords, q.at(k).word) &&
			(n.end() || !n.lowerCase() || n.closedClass() || in(choiceWords, n.word)) {
			return true
		}
	}
	return false
}

// compound reports whether the discourse noun at k modifies a noun after it
// ("response headers", "answer file"), so it names an HTTP or file thing
// rather than part of the conversation.
func (q parsedQuestion) compound(k int) bool {
	n := q.at(k + 1)
	return !n.end() && n.lowerCase() && !n.closedClass() && !in(reportingVerbs, n.word) &&
		(n.sForm() || in(wordSet(`file files header headers body bodies code codes time times size format history`), n.word)) &&
		!in(conjunctions, n.word)
}

// nounBefore reports whether a noun before j could be what a following "one"
// stands for: a plain noun, or a word headed by a determiner ("a broader
// route").
func (q parsedQuestion) nounBefore(j int) bool {
	open := func(t refToken) bool { return !t.end() && t.lowerCase() && !t.closedClass() }
	for k := 0; k < j; k++ {
		if q.plainNoun(k) || (open(q[k]) && (in(determiners, q.at(k-1).word) ||
			(open(q.at(k-1)) && in(determiners, q.at(k-2).word)))) {
			return true
		}
	}
	return false
}

// quantified reports whether a quantifier earlier in the question gives
// "its own" or "their own" a set to range over ("give each route its own
// timeout").
func (q parsedQuestion) quantified(i int) bool {
	for k := 0; k < i; k++ {
		if w := q[k].word; w == "each" || w == "every" || w == "all" {
			return true
		}
	}
	return false
}

// subjectNamed reports whether the clause holding i opens with a named
// subject after any question word and auxiliary: "Jul", a name or acronym, or
// a determiner and a noun ("Can the route keep its headers?"). A pronoun
// subject ("How do I set its timeout?") names nothing.
func (q parsedQuestion) subjectNamed(i int) bool {
	k := i
	for !q.at(k - 1).clauseEnd() {
		k--
	}
	for in(whWords, q.at(k).word) {
		k++
	}
	if q.at(k).finite() {
		k++
	}
	if k >= i {
		return false
	}
	t := q.at(k)
	switch {
	case t.word == "jul" || (!t.lowerCase() && !t.closedClass() && !t.end()):
		return true
	case in(wordsBeforeNouns, t.word) && k+1 < i:
		n := q.at(k + 1)
		return !n.closedClass() && !n.clauseEnd()
	}
	return false
}

// earlierPlural reports whether an open-class plural subject precedes i: a
// plural a verb or participle follows ("requests forwarded … keep their",
// "routes ignore their"), not an object ("add headers to their routes").
func (q parsedQuestion) earlierPlural(i int) bool {
	for k := i - 1; k >= 0; k-- {
		t, next := q.at(k), q.at(k+1)
		if t.sForm() && !t.closedClass() && (next.finite() || (!next.clauseEnd() && !next.closedClass())) {
			return true
		}
	}
	return false
}

// standsAlone reports whether the demonstrative at i is a pronoun ("validate
// that", "is this enabled") rather than a determiner ("that route").
func (q parsedQuestion) standsAlone(i int) bool {
	next := q.at(i + 1)
	return next.end() || next.finite()
}

// thatReference classifies "that". It is self-contained only where grammar
// proves it is not a demonstrative; every other reading keeps the context:
//
//   - "so that", "such that", and "that" before a subject ("that the route
//     is", "that it works") introduce a clause.
//   - After a noun, "that" with a finite verb is a relative pronoun ("a rule
//     that can match /api", "routes that have priority"), as it is after a
//     noun introduced by an article or quantifier ("a route that failed").
//   - A demonstrative never takes a plural, so "that" before a plural that a
//     verb, participle, phrase or object follows introduces a clause ("that
//     requests with a trailing slash reach", "that requests passed through",
//     "that retries are"), or is a relative pronoun before an -s verb with an
//     object ("a route that matches every path").
//   - After a predicate that takes a clause ("check", "verify", "be sure"),
//     "that" introduces one when its subject is a name, acronym or identifier
//     and a verb of the same clause follows ("check that gRPC is enabled").
//     A lower-case singular noun is ambiguous ("check that route is
//     enabled" may mean the route discussed), so it keeps the context.
//
// Anything else is a demonstrative ("make that route set a header",
// "configure that route with a rule that can match /api") or, with nothing of
// its own, a pronoun ("validate that", "Is that enabled?").
func (q parsedQuestion) thatReference(i int, contracted bool) referenceKind {
	prev, next, after := q.at(i-1), q.at(i+1), q.at(i+2)
	verbBefore := q.verbBefore(i - 1)
	switch {
	case contracted: // "that's" is a pronoun subject
	case q.at(i-2).word == "you" && in(speechVerbs, prev.word):
		// "Did you say that routes preserve headers?" reports the answer.
		return referenceWithContent
	case verbBefore && !in(clauseTakers, prev.word) && (next.finite() || next.clauseEnd()):
		// The object of a verb: "Doing that will break routes?", "If I
		// change that will Jul reload?".
	case in(thatConjunctions, prev.word):
		return referenceNone
	case in(clauseOpeners, next.word) && (in(clauseTakers, prev.word) || q.introducedNoun(i-1) ||
		(prev.sForm() && !prev.closedClass())):
		// "check that the route is", "a setting that the route uses"; not
		// "Is that the default?" or "Can I make that the default?".
		return referenceNone
	case next.finite() && !prev.end() && !in(pointing, prev.word):
		return referenceNone // relative: "a rule that can match"
	case q.introducedNoun(i-1) && (next.participle() || next.sForm() || q.takesObject(i+1)):
		return referenceNone // relative: "a route that failed", not "a route that way"
	case ((prev.sForm() && !prev.closedClass()) || q.introducedNoun(i-1)) && in(adverbs, next.word) &&
		!next.clauseEnd():
		return referenceNone // relative: "routes that never match"
	case (in(clauseTakers, prev.word) || (prev.sForm() && !prev.closedClass())) && next.sForm() &&
		(after.clauseEnd() || after.finite() || after.participle() ||
			in(prepositions, after.word) || q.takesObject(i+1) || q.takesObject(i+2)):
		// After a clause-taker or a plural noun; "What if that fails?" keeps.
		return referenceNone
	case in(clauseTakers, prev.word) && q.clauseSubject(i+1) && q.complementHasVerb(i+1):
		return referenceNone
	case in(clauseTakers, prev.word) && next.sForm() && next.lowerCase() && !next.closedClass() &&
		after.lowerCase() && !after.closedClass() && !after.sForm() && !after.end() && q.at(i+3).sForm():
		return referenceNone // "guarantee that retries preserve headers"
	case next.word == "jul" && after.sForm() && after.lowerCase() && !prev.end() && !prev.closedClass() &&
		!in(pointing, prev.word):
		return referenceNone // "I read that Jul supports HTTP/3"
	case in(clauseOpeners, next.word) && in(objectPronouns, prev.word) && q.at(i-2).lowerCase() &&
		!q.at(i-2).closedClass() && !q.at(i-2).end() && q.complementHasVerb(i+1):
		return referenceNone // "warn me that a certificate expires"
	case in(clauseOpeners, next.word) && !prev.end() && (!prev.closedClass() || prev.word == "jul") &&
		!in(pointing, prev.word) && q.finiteBeforeConjunction(i+1):
		// "detect that an upstream is down", "tell Jul that a route is",
		// "forget that the timeout is"; "make that the default" has no verb.
		return referenceNone
	case (prev.sForm() && !prev.closedClass()) && next.lowerCase() && !next.closedClass() &&
		(in(particles, after.word) || (after.sForm() && after.lowerCase() && !after.closedClass())):
		return referenceNone // relative: "requests that time out", "headers that contain secrets"
	case prev.sForm() && !prev.closedClass() && prev.lowerCase() && q.pluralObject(i-1) &&
		next.lowerCase() && !next.closedClass() && !next.sForm() && !next.end() &&
		(after.clauseEnd() || in(objectStarts, after.word) || !after.lowerCase()):
		return referenceNone // relative: "log requests that fail", "reject requests that lack a Host header"
	case in(clauseTakers, prev.word) && in(clauseQuantifiers, next.word) && q.complementHasVerb(i+2):
		return referenceNone // "verify that only admins can reload"
	case prev.finite() && in(adverbs, next.word) && !after.clauseEnd() && !q.at(i+3).clauseEnd():
		return referenceWithContent // a subject with a predicate: "Does that also affect WebSocket?"
	case prev.finite() && after.clauseEnd():
		// A subject pronoun before a one-word predicate: "Is that correct?",
		// "Is that enabled?".
	case !next.end() && !next.finite() && !in(prepositions, next.word) && !in(adverbs, next.word) &&
		(!next.participle() || !after.clauseEnd()):
		return referenceWithContent // a demonstrative: "that route"
	}
	kind := q.pronounReference(i)
	if kind == referenceBare && in(clauseTakers, prev.word) && !next.clauseEnd() {
		// Words follow a complement "that", so the question has its own
		// content to look up even when "that" may point back.
		return referenceWithContent
	}
	return kind
}

// verbBefore reports whether the word at j is a verb taking "that" as its
// object: an -ing form opening its clause ("Doing that"), or a word after a
// subject pronoun, "to" or a modal ("I change that", "to undo that").
func (q parsedQuestion) verbBefore(j int) bool {
	t, before := q.at(j), q.at(j-1)
	if t.end() || t.closedClass() || (!t.lowerCase() && !before.clauseEnd()) {
		return false
	}
	return (t.ingForm() && before.clauseEnd()) || in(subjectPronouns, before.word) || before.word == "to"
}

// pluralObject reports whether the plural at j is an object or follows a
// determiner ("log requests", "the routes"), not a verb after a subject
// ("Jul routes that request").
func (q parsedQuestion) pluralObject(j int) bool {
	before := q.at(j - 1)
	return in(determiners, before.word) || in(adverbs, before.word) || in(prepositions, before.word) ||
		(before.lowerCase() && !before.closedClass() && !before.end() && before.word != "jul")
}

// pronounReference classifies a pronoun with no content of its own. An
// earlier clause that names something proves the antecedent ("I set a timeout
// on an upstream but it is ignored", "enable HTTP/3 and test it"). An earlier
// clause with only other words ("For production traffic, is it supported?")
// gives the question something to look up but proves nothing, so it keeps the
// context; with nothing earlier the pronoun is bare.
func (q parsedQuestion) pronounReference(i int) referenceKind {
	switch q.antecedent(i) {
	case antecedentNamed:
		return referenceNone
	case antecedentWords:
		return referenceWithContent
	}
	return referenceBare
}

// introducedNoun reports whether the word at j ends a noun phrase that an
// article, quantifier or question word opens ("a route", "an exact route",
// "any listener", "which route"), so a following "that" is relative.
func (q parsedQuestion) introducedNoun(j int) bool {
	for k := j; k >= j-2; k-- {
		t := q.at(k)
		switch {
		case in(wordsBeforeNouns, t.word) || t.word == "which" || t.word == "what":
			return k < j
		case t.end() || t.closedClass() || in(pointing, t.word) || in(conjunctions, t.word):
			return false
		}
	}
	return false
}

// clauseSubject reports whether the words from start can only open a clause's
// subject, never follow a demonstrative "that": a name, acronym or identifier
// ("gRPC", "HTTP/3"), a gerund ("caching"), or a noun phrase with a plural head
// before its verb ("upstream health checks run"), or a gerund ("load balancing
// is"). A lower-case singular noun
// ("route") may be the thing discussed, so it does not qualify.
func (q parsedQuestion) clauseSubject(start int) bool {
	first := q.at(start)
	if !first.lowerCase() || first.gerund() {
		return true
	}
	for k := start; k < start+3; k++ {
		t := q.at(k)
		if t.clauseEnd() || t.closedClass() {
			return false
		}
		if t.sForm() {
			// The head of a compound before its auxiliary or an
			// intransitive verb ("route headers are set", "health checks
			// run"), not a verb ("rule runs first", "route serves
			// traffic", "route matches /api").
			next := q.at(k + 1)
			return k > start && !q.takesObject(k) &&
				(next.finite() || (in(intransitiveVerbs, next.word) && !next.sForm()))
		}
		if k > start && t.gerund() && q.at(k+1).finite() {
			return true // "load balancing is active"
		}
	}
	return false
}

// complementHasVerb reports whether the clause starting at its subject at
// start has a verb of its own: an auxiliary, an -s verb, or a verb taking an
// object. It ends at punctuation, a subordinating conjunction or a nested
// relative pronoun, whose verbs belong to another clause; "and" and "or" may
// join subjects ("that gRPC and WASM are enabled"). The word after "to" is
// never finite, and an -s word inside a prepositional phrase is a noun unless
// it takes an object.
func (q parsedQuestion) complementHasVerb(start int) bool {
	inPhrase := false
	for j := start; ; j++ {
		t := q.at(j)
		switch {
		case t.end() || in(relativePronouns, t.word) ||
			(t.clauseEnd() && t.word != "and" && t.word != "or"):
			return false
		case j > start && q.at(j-1).word == "to":
		case t.finite():
			if !in(nonFiniteForms, t.word) {
				return true
			}
		case in(prepositions, t.word):
			inPhrase = true
		case j == start:
		case q.takesObject(j) || in(intransitiveVerbs, t.word):
			return true
		case t.sForm() && !inPhrase && !q.at(j+1).clauseEnd():
			return true
		}
	}
}

// finiteBeforeConjunction reports whether an auxiliary or copula follows
// start in the same clause ("that an upstream is down"), not a bare verb
// joined by "and" ("give that a timeout and reload").
//
// An auxiliary right after a nested relative pronoun belongs to the relative
// clause ("give that a timeout that is longer"); after a relative clause with
// a verb of its own, the next auxiliary is the complement's ("that the route
// that matches /api is used").
func (q parsedQuestion) finiteBeforeConjunction(start int) bool {
	relative := false
	for k := start; !q.at(k).clauseEnd(); k++ {
		t := q.at(k)
		switch {
		case k > start && in(relativePronouns, t.word):
			relative = true
			n := k + 1
			for in(adverbs, q.at(n).word) {
				n++
			}
			if q.at(n).finite() {
				k = n // the relative clause's own auxiliary
			}
		case t.finite() && !in(nonFiniteForms, t.word):
			if relative && q.at(k-1).finite() {
				continue
			}
			return true
		}
	}
	return false
}

// takesObject reports whether the open-class word at j is directly followed by
// an object: a determiner, an object pronoun, or a name ("reach the upstream",
// "test it", "matches /api", "enable HTTP/3"). A common noun is not.
func (q parsedQuestion) takesObject(j int) bool {
	t, next := q.at(j), q.at(j+1)
	return !t.end() && t.lowerCase() && !t.closedClass() && !in(conjunctions, t.word) &&
		!strings.HasSuffix(t.word, "ly") &&
		(in(objectStarts, next.word) || (!next.end() && !next.lowerCase()))
}

// participle reports whether t could be a past form ("redirected", "set").
func (t refToken) participle() bool {
	return strings.HasSuffix(t.word, "ed") || in(irregularParticiples, t.word)
}

// sameReference decides "same". Like a pronoun it needs a standard of
// comparison. "the same port as the admin API" names one, and "Can two routes
// use the same port?", "Are the timeouts the same?" or "the same port for HTTP
// and HTTPS traffic" compare members of a set in their own clause:
// self-contained. "Is it the same?", "do the same for upstreams" and "the same
// upstream as before" have nothing of their own to compare: bare. Anything
// else ("the same upstream for WebSocket and restart", "the same upstream and
// enable retries") keeps the context. A set needs a conjunct that is plainly
// a noun: a name, acronym, identifier, path or plural.
func (q parsedQuestion) sameReference(i int) referenceKind {
	next := q.at(i + 1)
	httpResponse := (next.word == "response" || next.word == "responses") && !q.at(i+2).clauseEnd() &&
		q.at(i+2).word != "as"
	if in(reportingVerbs, q.at(i-1).word) || (in(discourseNouns, next.word) && !httpResponse && !q.compound(i+1)) {
		return referenceBare
	}
	for k := i - 1; !q.at(k).clauseEnd(); k-- {
		if t := q.at(k); in(quantifiers, t.word) || t.numeral() || (t.word == "one" && q.at(k-1).word == "than") {
			return referenceNone // "two routes", "for all routes", "more than one instance"
		}
	}
	if v := q.at(i - 2); q.at(i-1).word == "the" && next.clauseEnd() && v.lowerCase() && !v.closedClass() &&
		!v.sForm() && !in(conjunctions, v.word) && !v.end() {
		return referenceBare // the object of a verb: "Do upstreams need the same?"
	}
	if q.pluralSubject(i) {
		return referenceNone // "Can routes share", "Are the timeouts the same?"
	}
	for k := i + 1; !q.at(k).clauseEnd(); k++ {
		if w := q.at(k).word; w == "across" || w == "between" || w == "among" {
			return referenceNone // "the same across releases"
		}
	}
	// Without a noun of its own, "the same" is a pronoun ("do the same for").
	kind := referenceWithContent
	if next.clauseEnd() || in(prepositions, next.word) || next.word == "as" {
		kind = referenceBare
	}
	inPhrase := false
	for k := i + 1; !q.at(k).clauseEnd() || (inPhrase && (q.at(k).word == "and" || q.at(k).word == "or")); k++ {
		t := q.at(k)
		switch {
		case t.word == "as":
			standard := q.at(k + 1)
			switch {
			case in(anaphoricStandards, standard.word) || standard.end():
				return referenceBare // "as before", "as you suggested"
			case standard.word == "well":
				return kind // "as well" adds, it does not compare
			}
			return referenceNone // "as the proxy listener", "as HTTP", "as nginx"
		case in(quantifiers, t.word):
			return referenceNone // "for all routes"
		case t.word == "and" || t.word == "or":
			if !q.plainNoun(k+1) && (!inPhrase || !in(determiners, q.at(k+1).word)) {
				return kind // "and enable retries", "and restart"
			}
			return referenceNone // "for HTTP and HTTPS", "for the admin API and the proxy"
		case in(prepositions, t.word):
			inPhrase = true
		}
	}
	return kind
}

// plainNoun reports whether the word at k can only be a noun: a name,
// acronym, identifier or plural. A lower-case singular word ("restart") may be
// a verb, and so may a word that is only capitalized ("Enable"), so neither
// qualifies.
func (q parsedQuestion) plainNoun(k int) bool {
	t := q.at(k)
	if t.clauseEnd() || t.closedClass() {
		return false
	}
	capitalized := t.text == strings.ToUpper(t.text[:1])+t.word[1:] && !strings.ContainsAny(t.word, "0123456789._/+-")
	return t.sForm() || (!t.lowerCase() && !capitalized)
}

// gerund reports whether t could be an -ing noun ("caching", "balancing").
func (t refToken) gerund() bool { return strings.HasSuffix(t.word, "ing") && len(t.word) > 5 }

// ingForm also admits short -ing verbs ("using", "doing") where only a verb
// can stand, as after "worth" or at the start of a fragment.
func (t refToken) ingForm() bool {
	return strings.HasSuffix(t.word, "ing") && len(t.word) >= 5 && !strings.ContainsAny(t.word, "0123456789._/+-")
}

// numeral reports whether t is a number ("2", "10s").
func (t refToken) numeral() bool {
	return t.word != "" && t.word[0] >= '0' && t.word[0] <= '9'
}

// pluralSubject reports whether the clause holding i has a plural subject,
// which "the same" can range over: "Can routes share the same port?", "Are
// the timeouts the same?", "Routes can use the same upstream". The subject
// follows any question word, auxiliary and determiner, and is at most two
// open-class words long; an object ("add headers to the same upstream") is
// not a subject.
func (q parsedQuestion) pluralSubject(i int) bool {
	k := i
	// "HTTP and HTTPS" is one conjoined subject, not two clauses.
	for !q.at(k-1).clauseEnd() || (q.at(k-1).word == "and" && q.plainNoun(k-2) && q.plainNoun(k)) {
		k--
	}
	if q.at(k-1).word == "and" && in(subjectPronouns, q.at(k-2).word) {
		return false // "Do you and the docs mean the same thing?"
	}
	for in(whWords, q.at(k).word) {
		k++
	}
	if q.at(k).finite() {
		k++
	}
	if in(determiners, q.at(k).word) {
		k++
	}
	if q.plainNoun(k) && q.at(k+1).word == "and" && q.plainNoun(k+2) {
		return true // "Can HTTP and HTTPS share the same listener?"
	}
	for limit := k + 2; k < i && k < limit; k++ {
		t := q.at(k)
		if t.closedClass() || in(conjunctions, t.word) {
			return false
		}
		if t.sForm() {
			return !in(prepositions, q.at(k+1).word)
		}
	}
	return false
}

// dummyIt recognizes an "it" that stands for what follows rather than for
// anything said earlier: "Is it possible to validate…", "it's safe to…",
// "Is it possible for Jul to…". "Is it supported?", "Is it safe for
// production?" and "Is it configured to accept gRPC?" still refer back.
func (q parsedQuestion) dummyIt(i int, contracted bool) bool {
	// The predicate must follow a form of "be": "Is it possible", "it's
	// safe", "Would it be possible", "Is it really possible". "Will it fail
	// to match" and "Does it make sense to" have no copula, so "it" may be
	// the thing discussed.
	next, after := q.at(i+1), q.at(i+2)
	switch next.word {
	case "matter", "matters":
		if in(complementizers, after.word) || in(whWords, after.word) {
			return true // "Does it matter whether…", "Does it matter which order…"
		}
	case "take", "takes", "took":
		for k := i + 2; !q.at(k).clauseEnd(); k++ {
			if q.at(k).word == "to" && !q.at(k+1).clauseEnd() {
				return true // "How long does it take to reload?"
			}
		}
	case "make", "makes":
		if (after.word == "a" || after.word == "any" || after.word == "no") && q.at(i+3).word == "difference" &&
			(in(complementizers, q.at(i+4).word) || in(whWords, q.at(i+4).word)) {
			return true // "Does it make a difference whether retries are on?"
		}
	case "mean", "means":
		if after.word == "when" || after.word == "if" || after.word == "that" {
			return true // "What does it mean when a route is shadowed?"
		}
	case "seems", "seemed", "appears", "appeared", "seem", "appear":
		if after.word == "that" || after.word == "like" || in(clauseOpeners, after.word) ||
			(after.sForm() && (q.at(i+3).finite() || q.at(i+3).participle())) {
			return true // "It seems reloads are slow", "It seems that…"
		}
	}
	copula := contracted || in(copulas, q.at(i-1).word)
	j := i + 1
	for in(adverbs, q.at(j).word) || q.at(j).finite() || in(linkingVerbs, q.at(j).word) {
		copula = copula || in(copulas, q.at(j).word) || in(linkingVerbs, q.at(j).word)
		j++
	}
	if !copula {
		return false
	}
	predicate := q.at(j)
	if predicate.end() || in(subjectAdjectives, predicate.word) || q.at(j+1).word == "enough" {
		return false // "Is it able to…", "Is it fast enough to…" describe the thing
	}
	if p := predicate.word; !in(extrapositionParticiples, p) &&
		(in(irregularParticiples, p) || strings.HasSuffix(p, "ed") || strings.HasSuffix(p, "en")) {
		return false
	}
	if predicate.word == "worth" && q.at(j+1).ingForm() && !q.at(j+2).clauseEnd() {
		return true // "Is it worth enabling HTTP/3?", "Is it worth using HTTP/3?"
	}
	nounPredicate := false
	switch {
	case predicate.word == "worth" && q.at(j+1).word == "the" && q.at(j+3).word == "to":
		j += 2 // "Is it worth the effort to…"
	case (predicate.word == "a" || predicate.word == "an") && !q.at(j+1).closedClass():
		j++ // "Is it a good idea to…", "Is it a problem if…"
		nounPredicate = true
		if n := q.at(j + 1); n.word != "to" && !n.closedClass() && !n.clauseEnd() {
			j++
		}
	case predicate.lowerCase() && !predicate.closedClass() && q.at(j+2).word == "to" &&
		q.at(j+1).lowerCase() && !q.at(j+1).closedClass():
		j++ // "Is it common practice to…", "Is it good practice to…"
	}
	if nounPredicate && q.at(j+1).word == "when" && !q.at(j+2).clauseEnd() {
		return true // "Is it a problem when the upstream is slow?"
	}
	switch q.at(j + 1).word {
	case "to":
		// The infinitive needs an object or complement of its own, or must
		// need none ("safe to reload while serving"): "Is it safe to
		// enable?" may mean the thing discussed.
		verb := q.at(j + 2)
		if verb.end() || in(intransitiveVerbs, verb.word) {
			return !verb.end()
		}
		// A particle is not an object: "Is it safe to turn on?".
		k := j + 3
		for in(particles, q.at(k).word) {
			k++
		}
		return !q.at(k).clauseEnd()
	case "that", "whether", "if":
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

// extraposed reports whether a referring-looking "it" has a complement of its
// own later in its clause ("Does it make sense to enable retries?", "Is it
// guaranteed that retries preserve headers?", "Is it configured to accept
// gRPC?"). The complement gives the question something to look up, but "it"
// may still be the thing discussed, so the context is kept.
func (q parsedQuestion) extraposed(i int) bool {
	for k := i + 1; ; k++ {
		switch t := q.at(k); {
		case t.end():
			return false
		case t.word == "to" || t.word == "that" || t.word == "whether":
			return !q.at(k + 1).clauseEnd()
		}
	}
}

type antecedentEvidence int

const (
	antecedentNone  antecedentEvidence = iota
	antecedentWords                    // earlier words, but nothing they name
	antecedentNamed                    // an earlier clause names a thing
)

// antecedent reports what the clauses before the pronoun at i offer it. Words
// in the pronoun's own clause do not count ("What timeout should I set for
// it?"). A clause names a thing with a noun phrase an article or quantifier
// opens ("a timeout", "two upstreams") or with a name, acronym or identifier
// ("HTTP/3"), but not a fronted prepositional phrase ("For production
// traffic,", "Before enabling TLS,") or the conversation itself ("Thanks for
// the details,").
func (q parsedQuestion) antecedent(i int) antecedentEvidence {
	own := i
	for own > 0 && !q[own-1].clauseEnd() && (own == 1 || !in(temporalLinks, q[own-1].word)) {
		own--
	}
	// An adverbial gerund phrase inside the pronoun's clause leaves the words
	// before it as a clause of their own: "validate the config before
	// reloading it".
	for k := i - 1; k > own; k-- {
		if in(prepositions, q[k].word) && q[k+1].gerund() && k+1 < i && q.namesThing(own, k) {
			return antecedentNamed
		}
	}
	evidence := antecedentNone
	limit := own
	if own > 0 && in(temporalLinks, q[own-1].word) {
		limit = own - 1 // the clause before "once they are rejected"
	}
	for start := 0; start < limit; {
		end := start
		for end < limit && !q[end].clauseEnd() {
			end++
		}
		if q.namesThing(start, end) {
			return antecedentNamed
		}
		words := make([]string, 0, end-start)
		for _, t := range q[start:end] {
			words = append(words, t.word)
		}
		if len(tokenize(strings.Join(words, " "))) > 0 {
			evidence = antecedentWords
		}
		start = end + 1
	}
	return evidence
}

// namesThing reports whether q[start:end] is a clause that names a thing.
func (q parsedQuestion) namesThing(start, end int) bool {
	if start >= end || in(prepositions, q[start].word) {
		return false
	}
	if q.topic(start, end) && (end-start > 1 || !in(discourseNouns, q[end-1].word)) {
		return true // "TLS - how do I enable it?", "Caching API responses: is it safe?"
	}
	// "rewrite responses", "upstream responses" are HTTP responses; "your
	// response" or "the response" may be Jul's answer.
	if last, before := q[end-1].word, q.at(end-2); in(discourseNouns, last) &&
		((last != "response" && last != "responses") || end-1 == start || before.closedClass() || before.end()) {
		return false
	}
	for k := start; k < end; k++ {
		t := q[k]
		switch {
		case (in(determiners, t.word) || in(quantifiers, t.word) || t.numeral()) && k+1 < end && !q[k+1].closedClass() && !in(discourseNouns, q[k+1].word):
			return true
		case k > start && q.plainNoun(k) && !t.sForm():
			return true // a name, acronym or identifier
		case k > start && t.sForm() && t.lowerCase() && !t.closedClass() &&
			(k+1 == end || in(prepositions, q[k+1].word)) && !q[k-1].closedClass() && !q[k-1].end():
			return true // a plural object: "list routes", "preview changes before"
		case k > start && t.gerund() && !in(prepositions, q[k-1].word):
			return true // "enable caching"
		case t.word == "jul" && (k > start || k+1 < end):
			return true // "Jul crashes on reload", "configure Jul so that it reloads"
		}
	}
	return false
}

// topic reports whether q[start:end] is a verbless heading before a colon,
// semicolon or dash, naming what the question after it is about.
func (q parsedQuestion) topic(start, end int) bool {
	if w := q.at(end).word; w != ":" && w != ";" {
		return false
	}
	named := false
	for _, t := range q[start:end] {
		switch {
		case t.finite() || in(whWords, t.word) || in(referenceWords, t.word) || in(conversationWords, t.word) ||
			in(leadIns, t.word) || in(subjectPronouns, t.word):
			return false
		case !t.closedClass() && len(tokenize(t.word)) > 0:
			named = true
		}
	}
	return named
}

// discourseReference decides previous/earlier/above/former/latter/again.
// Only a described version, release or number proves they do not point at the
// conversation ("the previous version", "earlier releases", "above 1024",
// "earlier than 1.2"). Next to a discourse noun or reporting verb ("the
// previous answer", "as mentioned above") or with nothing else to look up
// ("Can you explain again?") they are bare; otherwise ("the above route", "the
// upstream from earlier") they keep the context and are looked up.
func (q parsedQuestion) discourseReference(i int) referenceKind {
	prev, next := q.at(i-1), q.at(i+1)
	switch {
	case in(discourseNouns, next.word) && q.compound(i+1):
		return referenceNone // "the previous response headers"
	case in(reportingVerbs, prev.word) || in(discourseNouns, next.word):
		return referenceBare
	case q[i].word == "former" || q[i].word == "latter":
		switch {
		case prev.word != "the":
			return referenceNone // "a former maintainer"
		case next.clauseEnd():
			return referenceBare // "the former"
		}
		// "the former for WebSocket", "Does the latter support retries?";
		// "the former maintainer" cannot be told apart, so it keeps too.
		return referenceWithContent
	case in(describedThings, strings.TrimSuffix(next.word, "'s")) || next.numeral() || (!next.end() && !next.lowerCase()):
		return referenceNone
	case in(wordsBeforeNouns, prev.word) && in(describedThings, q.at(i+2).word):
		return referenceNone
	}
	if q.ownContent(i) {
		return referenceWithContent
	}
	return referenceBare
}

// ownContent reports whether the question has words to look up besides its
// reference words.
func (q parsedQuestion) ownContent(i int) bool {
	words := make([]string, 0, len(q))
	for k, t := range q {
		if k != i && !in(referenceWords, t.word) && !in(conversationWords, t.word) {
			words = append(words, t.word)
		}
	}
	return len(tokenize(strings.Join(words, " "))) > 0
}
