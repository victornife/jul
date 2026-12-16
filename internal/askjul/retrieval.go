// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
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
	// includedCoverage is the share of the question's own informative weight
	// a carried topic must contain before it can stand in for the rest when
	// the operator includes turns for a question Jul reads as self-contained.
	// Unlike a follow-up, such a question gives no sign it refers back, so one
	// incidental shared word ("the best route for a hiking trip") is not
	// enough; at half of minCoverage the included turn supplies at most half
	// the evidence the question would need on its own.
	includedCoverage = minCoverage / 2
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
		{"test", "check", "probe", "tester", "simulate"},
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
		{"firewall", "waf"},
		{"turn", "enable"},
		{"configure", "config", "configuration"},
		{"configuration", "config", "configure"},
		{"see", "inspect", "observ", "view"},
		{"view", "inspect", "observ"},
		{"webassembly", "wasm"},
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
	case len(word) > 4 && strings.HasSuffix(word, "ied"):
		word = word[:len(word)-3] + "y"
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
// question shares most of its informative terms. Carried questions are pooled
// in only when the caller decided to use the context, and even then the
// question must share a term with the candidate unless it has no informative
// terms of its own ("Why?"). An unrelated question can therefore never inherit
// an earlier topic. Build capability questions stay on
// general retrieval so they can cite this binary.
func matchCuratedQuestion(c *corpus, question string, contextQuestions []string) *curatedQuestion {
	if strings.Contains(strings.ToLower(question), "build") {
		return nil
	}
	own := queryTerms(question)
	terms := own
	if len(contextQuestions) > 0 {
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

// coverage is the IDF-weighted share of the question's terms that a topic
// contains, directly or through a synonym. Each term also counts by its
// weight in terms.
func (idx *retrievalIndex) coverage(t indexedTopic, terms map[string]float64) float64 {
	total, matched := 0.0, 0.0
	for term, share := range terms {
		// A derived command token ("jul retry") the corpus never uses says
		// nothing beyond its word, which is counted on its own.
		if strings.HasPrefix(term, "jul:") && idx.df[term] == 0 {
			continue
		}
		weight := idx.idf(term) * share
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

// rank scores every topic for the question. The caller passes carried context
// only when the request uses it; without it a question ranks exactly as in a
// fresh session. With it, a carried topic qualifies only a question that names
// nothing of its own or shares a term with that topic, so an earlier topic can
// neither admit an unrelated question nor crowd out a valid new one.
func (idx *retrievalIndex) rank(question string, contextQuestions []string, carried []string) []scoredTopic {
	return idx.rankCarried(question, contextQuestions, carried, 0)
}

// rankIncluded ranks a question Jul reads as self-contained against turns
// the operator chose to include: a carried topic qualifies it only when the
// question's own terms already cover includedCoverage of that topic.
func (idx *retrievalIndex) rankIncluded(question string, contextQuestions []string, carried []string) []scoredTopic {
	return idx.rankCarried(question, contextQuestions, carried, includedCoverage)
}

// singlesOut reports whether the question's own words point to one of the
// distinct earlier exchanges: the topics of some turn cover them better than
// those of every turn about different topics ("Why does that route have
// priority?" after a first-proxy and a route-selection turn). Words that match
// neither, or both equally ("Is that the default?"), leave it open.
func (idx *retrievalIndex) singlesOut(question string, turns []Turn) bool {
	own := queryTerms(question)
	if len(own) == 0 {
		return false
	}
	coverage := make(map[string]float64, len(idx.topics))
	for _, t := range idx.topics {
		coverage[t.topic.ID] = idx.coverage(t, own)
	}
	var best []string
	bestShare, rival := 0.0, 0.0
	for _, turn := range turns {
		if len(turn.TopicIDs) == 0 {
			continue
		}
		share := 0.0
		for _, id := range turn.TopicIDs {
			share = math.Max(share, coverage[id])
		}
		switch {
		case best != nil && sameTopics(turn.TopicIDs, best):
		case share > bestShare:
			rival = math.Max(rival, bestShare)
			best, bestShare = turn.TopicIDs, share
		default:
			rival = math.Max(rival, share)
		}
	}
	return bestShare > 0 && bestShare > rival
}

func (idx *retrievalIndex) rankCarried(question string, contextQuestions []string, carried []string, minShare float64) []scoredTopic {
	own := queryTerms(question)
	questionTerms := expand(own)
	contextTerms := expand(queryTerms(contextQuestions...))
	for term := range questionTerms {
		delete(contextTerms, term)
	}
	// A follow-up that refers back is read as asking about its referent: a
	// topic the conversation has not carried must cover the question with
	// the earlier questions' words filled in, so a generic verb ("How do I
	// test that?") cannot select a page about something else.
	resolved := own
	if minShare == 0 && len(contextQuestions) > 0 {
		resolved = maps.Clone(own)
		for term := range queryTerms(contextQuestions...) {
			if _, ok := resolved[term]; !ok {
				resolved[term] = contextWeight
			}
		}
	}
	scored := make([]scoredTopic, 0, len(idx.topics))
	best := 0.0
	for _, t := range idx.topics {
		q := idx.score(t, questionTerms)
		c := idx.score(t, contextTerms)
		coverage := idx.coverage(t, own)
		score := q + contextWeight*c
		if !slices.Contains(carried, t.topic.ID) && len(resolved) != len(own) {
			// Rank by how much of the resolved question the page answers,
			// so a page that repeats the verb cannot outrank one about the
			// referent.
			coverage = idx.coverage(t, resolved)
			score *= coverage
		}
		scored = append(scored, scoredTopic{topic: t.topic, question: q, score: score, coverage: coverage})
		best = math.Max(best, q)
	}
	if len(carried) > 0 {
		bonus := math.Max(best, minRelevance) * carriedBonus
		// A carried topic stands in for the question's own evidence only when
		// it names nothing of its own or shares more than minShare with it.
		for i := range scored {
			if slices.Contains(carried, scored[i].topic.ID) {
				scored[i].score += bonus
				if len(own) == 0 || (scored[i].coverage > 0 && scored[i].coverage >= minShare) {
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
		// A supporting source may use only its share of what the lead left,
		// so one long general page cannot crowd out several focused ones.
		size := len(candidate.topic.Content)
		if i > 0 && size > (maxSourceBytes-total)/(maxSources-len(out.topics)) {
			continue
		}
		if total+size > maxSourceBytes {
			continue
		}
		out.topics = append(out.topics, candidate.topic)
		total += size
	}
	return out
}

// capabilityNames are phrases that name an optional build capability. A
// question that names one asks about that feature, so a build without it
// answers unsupported even when a general page that mentions the feature
// ranks first. Only unambiguous names are listed: core features share words
// with some capabilities (gRPC passthrough, HTTP streaming, Kubernetes
// deployment), and Console questions are answered on every build.
var capabilityNames = map[string][]string{
	"acme":         {"acme", "let's encrypt", "letsencrypt"},
	"brotli":       {"brotli"},
	"consul":       {"consul"},
	"grpc":         {"transcoding", "transcode"},
	"http3":        {"http3", "http/3", "quic"},
	"importer":     {"importer", "nginx import"},
	"kubernetes":   {"kubernetes discovery", "kubernetes endpoints"},
	"otel":         {"otel", "opentelemetry", "otlp"},
	"stream_proxy": {"stream_proxy", "tcp proxy", "udp proxy", "l4 proxy"},
	"waf":          {"waf", "web application firewall", "coraza", "modsecurity"},
	"wasm_plugins": {"wasm", "webassembly"},
	"zstd":         {"zstd", "zstandard"},
}

// capabilityPhrases holds capabilityNames tokenized like a question.
var capabilityPhrases = map[string][][]string{}

func init() {
	for capability, phrases := range capabilityNames {
		for _, phrase := range phrases {
			capabilityPhrases[capability] = append(capabilityPhrases[capability], tokenize(phrase))
		}
	}
}

// namedCapabilities lists, sorted, the optional capabilities the question
// asks about. A capability named only to exclude it ("a reverse proxy
// without WebAssembly") is not one the answer depends on.
func namedCapabilities(question string) []string {
	own := queryTerms(question)
	words := strings.Fields(nonWord.ReplaceAllString(strings.ToLower(question), " "))
	var out []string
	for capability, phrases := range capabilityPhrases {
		for i, terms := range phrases {
			if len(terms) > 0 && !slices.ContainsFunc(terms, func(term string) bool { return own[term] == 0 }) &&
				!onlyExcluded(words, strings.Fields(nonWord.ReplaceAllString(capabilityNames[capability][i], " "))) {
				out = append(out, capability)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

var nonWord = regexp.MustCompile(`[^a-z0-9/']+`)

// exclusionCues mark the words that follow as something the operator wants
// to avoid.
var exclusionCues = [][]string{
	{"without"}, {"avoid"}, {"avoiding"}, {"except"}, {"excluding"}, {"instead", "of"},
	{"rather", "than"}, {"not", "use"}, {"not", "using"}, {"don't", "use"}, {"dont", "use"}, {"no", "need", "for"},
}

// onlyExcluded reports whether every literal occurrence of phrase in words
// follows an exclusion cue within the three preceding words. A phrase matched
// only through stemming has no literal occurrence and is not excluded.
func onlyExcluded(words, phrase []string) bool {
	found := false
	for i := 0; i+len(phrase) <= len(words); i++ {
		if !slices.Equal(words[i:i+len(phrase)], phrase) {
			continue
		}
		found = true
		if !excludedAt(words, i) {
			return false
		}
	}
	return found
}

func excludedAt(words []string, at int) bool {
	return exclusionStart(words, at) >= 0
}

// exclusionStart returns where the exclusion cue before words[at] begins, or
// -1 when the word is not excluded.
func exclusionStart(words []string, at int) int {
	for start := max(0, at-4); start < at; start++ {
		for _, cue := range exclusionCues {
			end := start + len(cue)
			if end <= at && at-end <= 2 && slices.Equal(words[start:end], cue) {
				return start
			}
		}
	}
	return -1
}

var (
	clauseBreak = regexp.MustCompile(`[;,.?!:()]+`)
	clauseWords = map[string]bool{"and": true, "but": true, "or": true, "so": true, "then": true,
		"how": true, "what": true, "where": true, "why": true, "which": true, "when": true}
)

// withoutExclusions drops each clause that excludes an optional capability,
// from its cue to the end of the clause, so "How do I configure a reverse
// proxy without using WebAssembly?" is looked up as a reverse proxy question.
// It returns the question unchanged when nothing is excluded or nothing would
// be left.
func withoutExclusions(question string) string {
	var kept []string
	changed := false
	for _, clause := range clauseBreak.Split(strings.ToLower(question), -1) {
		words := strings.Fields(nonWord.ReplaceAllString(clause, " "))
		drop := make([]bool, len(words))
		for _, names := range capabilityNames {
			for _, name := range names {
				phrase := strings.Fields(nonWord.ReplaceAllString(name, " "))
				for i := 0; i+len(phrase) <= len(words); i++ {
					if !slices.Equal(words[i:i+len(phrase)], phrase) {
						continue
					}
					start := exclusionStart(words, i)
					if start < 0 {
						continue
					}
					end := i + len(phrase)
					for end < len(words) && !clauseWords[words[end]] {
						end++
					}
					for j := start; j < end; j++ {
						drop[j] = true
					}
					changed = true
				}
			}
		}
		for i, word := range words {
			if !drop[i] {
				kept = append(kept, word)
			}
		}
	}
	if !changed || len(kept) == 0 {
		return question
	}
	return strings.Join(kept, " ")
}

func gatedOn(topic corpusTopic, capabilities []string) bool {
	return slices.ContainsFunc(topic.Capabilities, func(capability string) bool {
		return slices.Contains(capabilities, capability)
	})
}

// namedUnsupported reports the question as unsupported when it names a
// capability this build lacks and a source gated on that capability shares
// evidence with the question. The best-ranked such source is the guidance.
func namedUnsupported(question string, ranked []scoredTopic, compiled map[string]bool) (selection, bool) {
	var missing []string
	for _, capability := range namedCapabilities(question) {
		if !compiled[capability] {
			missing = append(missing, capability)
		}
	}
	if len(missing) == 0 {
		return selection{}, false
	}
	for _, candidate := range ranked {
		if candidate.coverage > 0 && gatedOn(candidate.topic, missing) {
			return selection{missing: missing, blocked: []corpusTopic{candidate.topic}}, true
		}
	}
	return selection{}, false
}

// preferNamed ranks the sources of a compiled capability the question names
// ahead of general pages that mention it, so "Where do I put the Web
// Application Firewall configuration?" leads with the WAF documentation. It
// changes nothing unless one of those sources could lead on its own merits.
func preferNamed(question string, ranked []scoredTopic, compiled map[string]bool) []scoredTopic {
	var named []string
	for _, capability := range namedCapabilities(question) {
		if compiled[capability] {
			named = append(named, capability)
		}
	}
	if len(named) == 0 || !slices.ContainsFunc(ranked, func(candidate scoredTopic) bool {
		return gatedOn(candidate.topic, named) && candidate.score >= minRelevance && candidate.coverage >= minCoverage
	}) {
		return ranked
	}
	front := func(candidate scoredTopic) bool {
		return gatedOn(candidate.topic, named) && candidate.score >= minRelevance
	}
	out := make([]scoredTopic, 0, len(ranked))
	for _, candidate := range ranked {
		if front(candidate) {
			out = append(out, candidate)
		}
	}
	for _, candidate := range ranked {
		if !front(candidate) {
			out = append(out, candidate)
		}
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
