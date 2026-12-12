// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Retrieval for open questions is deterministic lexical ranking (BM25) over
// the release-bound corpus plus one generated build-capabilities topic. It
// never fetches, embeds or reads files at runtime.

const (
	buildTopicID = "build-capabilities"
	// minRelevance is the lowest BM25 score that counts as evidence. It was
	// calibrated against evaluation.toml so that off-corpus questions return
	// insufficient evidence instead of weakly related sections.
	minRelevance = 4.0
	// relativeCutoff keeps secondary sources only when they are comparably
	// relevant to the best match.
	relativeCutoff = 0.45
	// contextWeight scales terms from carried-forward questions so they steer
	// a follow-up without outweighing what the operator just asked.
	contextWeight = 0.4
	// carriedBonus is added, as a fraction of the best question score, to
	// topics the operator chose to carry forward.
	carriedBonus = 0.6
	// minCoverage is the share of the question's informative weight (by IDF)
	// that the best topic must contain. It rejects questions that match the
	// corpus on one incidental word.
	minCoverage = 0.5
	// synonymWeight scales curated synonyms added to a question.
	synonymWeight = 0.6
	bm25K1        = 1.2
	bm25B         = 0.75
)

var (
	tokenPattern = regexp.MustCompile(`[a-z0-9]+(?:[_.\-/][a-z0-9]+)*`)
	stopwords    = map[string]struct{}{}
)

func init() {
	for _, word := range strings.Fields(`a about above after again all also am an and any are as at be because been
		before being below between both but by can could did do does doing done down during each either else
		ever every few for from further get gets got had has have having he her here hers how i if in into is
		it its itself just me more most my myself no nor not now of off on once only or other our ours out
		over own please same should so some such than that the their them then there these they this those
		through to too under until up us very was we were what when where which while who whom why will with
		would you your yours jul want need tell explain show use using way work works go even though make
		happen happens like kind thing things possible possibly`) {
		stopwords[word] = struct{}{}
	}
}

// synonyms maps a stemmed question term to stemmed documentation terms that
// operators use interchangeably. It is curated, small and release-bound.
var synonyms = map[string][]string{}

func init() {
	for _, group := range [][]string{
		{"validate", "check", "lint", "valid", "jul:check"},
		{"verify", "check", "validate", "jul:check"},
		{"valid", "check", "validate", "jul:check"},
		{"test", "check", "probe"},
		{"backend", "upstream"},
		{"upstream", "backend"},
		{"route", "location", "match"},
		{"location", "route"},
		{"routing", "location", "match"},
		{"wrong", "unexpected", "mismatch", "select", "route", "match", "location"},
		{"mismatch", "wrong", "route", "match", "location"},
		{"https", "tls", "acme", "certificate"},
		{"certificate", "tls", "acme", "cert"},
		{"cert", "certificate", "tls"},
		{"letsencrypt", "acme"},
		{"encrypt", "acme"},
		{"restart", "reload"},
		{"reload", "restart"},
		{"apply", "reload", "plan"},
		{"password", "secret", "credential"},
		{"token", "secret", "credential"},
		{"key", "secret", "credential"},
		{"start", "serve", "run"},
		{"run", "serve", "start"},
		{"http3", "quic"},
		{"quic", "http3"},
		{"websocket", "upgrade"},
		{"slow", "timeout", "latency"},
		{"down", "health", "unhealthy"},
		{"login", "auth"},
		{"authenticat", "auth"},
	} {
		head := stem(group[0])
		for _, word := range group[1:] {
			synonyms[head] = append(synonyms[head], stem(word))
		}
	}
}

type indexedTopic struct {
	topic   corpusTopic
	weights map[string]float64
	length  float64
}

type retrievalIndex struct {
	topics []indexedTopic
	df     map[string]int
	avgLen float64
}

type scoredTopic struct {
	topic    corpusTopic
	question float64
	score    float64
	coverage float64
}

// tokenize lowercases text and returns stemmed terms. Compound identifiers
// such as config_authority or --listen also yield their parts.
//
// "jul" is a stopword, so "jul check" also yields the command term "jul:check";
// that keeps command questions from collapsing to a common word.
func tokenize(text string) []string {
	var out []string
	raws := tokenPattern.FindAllString(strings.ToLower(text), -1)
	for i, raw := range raws {
		if raw == "jul" && i+1 < len(raws) {
			if _, stop := stopwords[raws[i+1]]; !stop && len(raws[i+1]) > 1 {
				out = append(out, "jul:"+stem(raws[i+1]))
			}
		}
		parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '_' || r == '.' || r == '-' || r == '/' })
		if len(parts) > 1 {
			out = append(out, raw)
		}
		for _, part := range parts {
			if _, stop := stopwords[part]; stop || len(part) < 2 {
				continue
			}
			out = append(out, stem(part))
		}
	}
	return out
}

// stem folds common English inflections so that validate, validates,
// validated, validating and validation share one term.
func stem(word string) string {
	if word[0] >= '0' && word[0] <= '9' {
		return word
	}
	switch {
	case len(word) > 5 && strings.HasSuffix(word, "ies"):
		word = word[:len(word)-3] + "y"
	case len(word) > 6 && strings.HasSuffix(word, "ions"):
		word = word[:len(word)-4]
	case len(word) > 6 && strings.HasSuffix(word, "ion"):
		word = word[:len(word)-3]
	case len(word) > 5 && strings.HasSuffix(word, "ing"):
		word = word[:len(word)-3]
	case len(word) > 4 && strings.HasSuffix(word, "ed"):
		word = word[:len(word)-2]
	case len(word) > 3 && strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss"):
		word = word[:len(word)-1]
	}
	if len(word) > 4 && strings.HasSuffix(word, "e") {
		word = word[:len(word)-1]
	}
	return word
}

func newRetrievalIndex(topics []corpusTopic) *retrievalIndex {
	idx := &retrievalIndex{df: make(map[string]int)}
	total := 0.0
	for _, topic := range topics {
		weights := make(map[string]float64)
		add := func(text string, weight float64) {
			for _, term := range tokenize(text) {
				weights[term] += weight
			}
		}
		add(topic.Heading, 5)
		add(strings.ReplaceAll(topic.ID, "-", " "), 12)
		add(topic.Content, 1)
		length := 0.0
		for term, weight := range weights {
			length += weight
			idx.df[term]++
		}
		total += length
		idx.topics = append(idx.topics, indexedTopic{topic: topic, weights: weights, length: length})
	}
	if len(idx.topics) > 0 {
		idx.avgLen = total / float64(len(idx.topics))
	}
	return idx
}

func (idx *retrievalIndex) score(t indexedTopic, terms map[string]float64) float64 {
	score := 0.0
	for term, queryWeight := range terms {
		tf := t.weights[term]
		if tf == 0 {
			continue
		}
		idf := idx.idf(term)
		norm := tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*t.length/idx.avgLen))
		score += queryWeight * idf * norm
	}
	return score
}

func queryTerms(texts ...string) map[string]float64 {
	terms := make(map[string]float64)
	for _, text := range texts {
		for _, term := range tokenize(text) {
			terms[term] = 1
		}
	}
	return terms
}

// matchCuratedQuestion reuses a reviewed topic mapping only when the operator's
// question shares most of its informative terms. The current question is
// classified first: carried questions are pooled in only when it refers back,
// and even then it must share a term with the candidate unless it has no
// informative terms of its own ("What about it?"). An unrelated question can
// therefore never inherit an earlier topic. Build capability questions stay on
// general retrieval so they can cite this binary.
func matchCuratedQuestion(c *corpus, question string, contextQuestions []string) *curatedQuestion {
	if strings.Contains(strings.ToLower(question), "build") {
		return nil
	}
	own := queryTerms(question)
	terms := own
	if refersBack(question) && len(contextQuestions) > 0 {
		terms = queryTerms(append([]string{question}, contextQuestions...)...)
	}
	if len(terms) < 3 {
		return nil
	}
	var best *curatedQuestion
	bestCoverage := 0.0
	for _, candidate := range c.manifest.Questions {
		candidateTerms := queryTerms(append([]string{candidate.Text}, candidate.Keywords...)...)
		ownMatched := 0
		for term := range own {
			if candidateTerms[term] > 0 {
				ownMatched++
			}
		}
		if ownMatched == 0 && len(own) > 0 {
			continue
		}
		matched := 0
		for term := range terms {
			if candidateTerms[term] > 0 {
				matched++
			}
		}
		coverage := float64(matched) / float64(len(terms))
		if coverage > bestCoverage {
			best, bestCoverage = &candidate, coverage
		}
	}
	if bestCoverage < 0.55 {
		return nil
	}
	return best
}

// expand adds curated synonyms at reduced weight.
func expand(terms map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(terms))
	for term, weight := range terms {
		out[term] = math.Max(out[term], weight)
		for _, synonym := range synonyms[term] {
			out[synonym] = math.Max(out[synonym], weight*synonymWeight)
		}
	}
	return out
}

func (idx *retrievalIndex) idf(term string) float64 {
	n := float64(len(idx.topics))
	df := float64(idx.df[term])
	return math.Log(1 + (n-df+0.5)/(df+0.5))
}

// coverage is the IDF-weighted share of the question's own terms that a
// topic contains, directly or through a synonym.
func (idx *retrievalIndex) coverage(t indexedTopic, terms map[string]float64) float64 {
	total, matched := 0.0, 0.0
	for term := range terms {
		weight := idx.idf(term)
		total += weight
		if t.weights[term] > 0 {
			matched += weight
			continue
		}
		for _, synonym := range synonyms[term] {
			if t.weights[synonym] > 0 {
				matched += weight * synonymWeight
				break
			}
		}
	}
	if total == 0 {
		return 0
	}
	return matched / total
}

// rank scores every topic for the question. Carried context steers ranking
// only when the question refers back to it; a self-contained question ranks
// exactly as it would in a fresh session, so an earlier topic can neither
// admit an unrelated question nor crowd out a valid new one.
func (idx *retrievalIndex) rank(question string, contextQuestions []string, carried []string) []scoredTopic {
	if !refersBack(question) {
		contextQuestions, carried = nil, nil
	}
	own := queryTerms(question)
	questionTerms := expand(own)
	contextTerms := expand(queryTerms(contextQuestions...))
	for term := range questionTerms {
		delete(contextTerms, term)
	}
	scored := make([]scoredTopic, 0, len(idx.topics))
	best := 0.0
	for _, t := range idx.topics {
		q := idx.score(t, questionTerms)
		c := idx.score(t, contextTerms)
		scored = append(scored, scoredTopic{topic: t.topic, question: q, score: q + contextWeight*c, coverage: idx.coverage(t, own)})
		best = math.Max(best, q)
	}
	if len(carried) > 0 {
		bonus := math.Max(best, minRelevance) * carriedBonus
		// A carried topic stands in for the question's own evidence only when
		// it names nothing of its own or shares a term with that topic.
		for i := range scored {
			if slices.Contains(carried, scored[i].topic.ID) {
				scored[i].score += bonus
				if len(own) == 0 || scored[i].coverage > 0 {
					scored[i].coverage = 1
				}
			}
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].topic.ID < scored[j].topic.ID
	})
	return scored
}

// selection is the outcome of open-question retrieval.
type selection struct {
	topics  []corpusTopic
	missing []string // capabilities a better-matching topic needs but this build lacks
	blocked []corpusTopic
}

// selectOpen chooses up to maxSources supported topics within the source
// budget. Eligibility comes from the current question: the leading source is
// the best-ranked topic the question itself qualifies (a carried topic counts
// only when the question refers back to it), so an earlier topic can neither
// admit an unrelated question nor crowd out a valid new one. A topic needing
// an uncompiled capability is never sent; when it leads, the caller reports
// the build as unsupported.
func selectOpen(ranked []scoredTopic, compiled map[string]bool) selection {
	var out selection
	lead := -1
	for i, candidate := range ranked {
		if candidate.score < minRelevance {
			break
		}
		if candidate.coverage >= minCoverage {
			lead = i
			break
		}
	}
	if lead < 0 {
		return out
	}
	if lacking := missingCapabilities(ranked[lead].topic.Capabilities, compiled); len(lacking) > 0 {
		out.blocked = append(out.blocked, ranked[lead].topic)
		out.missing = lacking
		return out
	}
	floor := ranked[lead].score * relativeCutoff
	total := 0
	for i, candidate := range ranked[lead:] {
		if candidate.score < floor || candidate.score < minRelevance || len(out.topics) == maxSources {
			break
		}
		// A supporting source must share evidence with the current question,
		// unless a back-reference resolved it to a carried topic.
		if i > 0 && candidate.coverage == 0 {
			continue
		}
		if len(missingCapabilities(candidate.topic.Capabilities, compiled)) > 0 {
			continue
		}
		size := len(candidate.topic.Content)
		if total+size > maxSourceBytes {
			continue
		}
		out.topics = append(out.topics, candidate.topic)
		total += size
	}
	return out
}

func missingCapabilities(required []string, compiled map[string]bool) []string {
	var out []string
	for _, capability := range required {
		if !compiled[capability] {
			out = append(out, capability)
		}
	}
	return out
}

// buildTopic renders the public build identity as a citable source, so that
// "does this build include X" answers cite the binary itself.
func buildTopic(build buildIdentity) corpusTopic {
	names := make([]string, 0, len(build.Capabilities))
	for name := range build.Capabilities {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("# Build capabilities of this Jul binary\n\n")
	b.WriteString("This answer is about the Jul build that is running: product " + build.Product +
		", version " + build.Version + ", commit " + build.Commit + ", " + build.OS + "/" + build.Arch + ".")
	if build.Dirty {
		b.WriteString(" The build has uncommitted changes and is not a release build.")
	}
	b.WriteString("\n\nOptional features are compiled in with build tags. Compiled into this build:\n\n")
	for _, name := range names {
		state := "not compiled"
		if build.Capabilities[name] {
			state = "compiled"
		}
		b.WriteString("- " + name + " (" + strings.ReplaceAll(name, "_", " ") + "): " + state + "\n")
	}
	b.WriteString("\nCheck locally with `jul version` and `jul capabilities --json`; a server reports the same " +
		"flags at `GET /api/v1/capabilities`. A feature that is not compiled in cannot be enabled by configuration; " +
		"use a build or package that includes its tag.\n")
	content := b.String()
	sum := sha256.Sum256([]byte(content))
	return corpusTopic{
		ID:      buildTopicID,
		Source:  "jul capabilities --json",
		Heading: "Build capabilities of this Jul binary",
		SHA256:  hex.EncodeToString(sum[:]),
		Content: content,
	}
}

var (
	referencePattern = regexp.MustCompile(`(?i)\b(that|this|it|its|those|these|them|they|same|above|previous|earlier|former|latter)\b`)
	// selfReference names the running Jul itself ("this build"), which needs
	// no earlier question to resolve.
	selfReference = regexp.MustCompile(`(?i)\bthis\s+(build|binary|jul|release|version|package|installation|install|instance|server|console)\b`)
	// dummySubject is an "it" that stands for what follows, not for anything
	// said earlier ("Is it possible to validate a configuration?"). A bare
	// "Is it supported?" still refers back.
	dummySubject = regexp.MustCompile(`(?i)\b(?:(?:is|was|isn't|wasn't)\s+it|it\s+is)\s+(?:possible|necessary|safe|ok|okay|recommended|required|supported|allowed|advisable|better|best|common|normal|wise)\s+(?:to|for)\b`)
	// Require a clause determiner so "that route has priority" remains a
	// demonstrative reference rather than being mistaken for a complement clause.
	clausalThat = regexp.MustCompile(`(?i)\bthat\s+(?:the|a|an|this|my|your|our|their|its)\s+[a-z][a-z0-9_-]*(?:\s+[a-z][a-z0-9_-]*)?\s+(?:is|are|was|were|has|have|had|does|do|did|can|could|will|would|should|must|might|may)\b`)
	// A demonstrative "that" only takes a singular noun, so a bare subject
	// with a plural verb forms a complement clause ("that retries are enabled").
	bareCopulaThat = regexp.MustCompile(`(?i)\bthat\s+[a-z][a-z0-9_-]*\s+(?:are|were)\b`)
	// Directly after a verb of checking or knowing, "that" introduces a
	// clause whatever its subject ("check that gRPC is enabled"). After "if",
	// "whether" or a question word it stays a reference ("if that route is").
	verbClauseThat = regexp.MustCompile(`(?i)\b(?:check\w*|verif\w*|confirm\w*|ensur\w*|mak\w*\s+sure|prov\w*|test\w*|validat\w*|see|sees|seeing|know\w*|tell\w*|show\w*|assert\w*|determin\w*|guarant\w*|expect\w*|mean\w*)\s+that\s+[a-z][a-z0-9_.-]*\s+(?:is|was|has|does|can|will|works|runs|supports)\b`)
)

// refersBack reports whether a question leans on something said earlier.
func refersBack(question string) bool {
	question = selfReference.ReplaceAllString(question, " ")
	question = dummySubject.ReplaceAllString(question, " ")
	question = clausalThat.ReplaceAllString(question, " ")
	question = bareCopulaThat.ReplaceAllString(question, " ")
	question = verbClauseThat.ReplaceAllString(question, " ")
	return referencePattern.MatchString(question)
}
