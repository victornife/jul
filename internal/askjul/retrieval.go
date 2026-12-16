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
	"acme":     {"acme", "let's encrypt", "letsencrypt"},
	"brotli":   {"brotli"},
	"consul":   {"consul"},
	"grpc":     {"transcoding", "transcode"},
	"http3":    {"http3", "http/3", "http 3", "quic"},
	"importer": {"importer", "nginx import"},
	"kubernetes": {"kubernetes", "kubernetes discovery", "kubernetes endpoints", "kubernetes service discovery",
		"kubernetes upstream", "kubernetes upstreams", "kubernetes provider", "endpointslice", "endpointslices",
		"discovery.kubernetes"},
	"otel":         {"otel", "opentelemetry", "otlp"},
	"stream_proxy": {"stream_proxy", "tcp proxy", "udp proxy", "l4 proxy"},
	"waf":          {"waf", "web application firewall", "coraza", "modsecurity"},
	"wasm_plugins": {"wasm", "webassembly"},
	"zstd":         {"zstd", "zstandard"},
}

// namedCapabilities lists, sorted, the optional capabilities the question
// asks about. A capability named only to exclude it ("a reverse proxy
// without WAF or WebAssembly") is not one the answer depends on, nor is one
// the operator wants only if available ("HTTP/3, optionally with WAF"), and
// words that merely occur apart ("application traffic … web server … a
// firewall") do not name one.
func namedCapabilities(question string) []string {
	required, _ := capabilityMentions(question)
	return required
}

// capabilityMentions classifies, sorted, the capabilities the question names
// by phrase: required ones the answer depends on, and optional ones the
// operator wants only where the build has them. A capability with both kinds
// of mention is required; one named only in exclusions is in neither list.
func capabilityMentions(question string) (required, optional []string) {
	words := questionWords(question)
	excluded := exclusionMask(words)
	optionalAt := optionalMask(words)
	for capability, names := range capabilityWords {
		need, want := false, false
		for _, name := range names {
			for i := range words {
				// Kubernetes alone is a deployment platform; it names
				// the discovery capability only beside a discovery word.
				if len(name) == 1 && name[0] == "kubernetes" && !nearDiscovery(words, i) {
					continue
				}
				if phraseAt(words, i, name) && !excluded[i] {
					need = need || !optionalAt[i]
					want = want || optionalAt[i]
				}
			}
		}
		switch {
		case need:
			required = append(required, capability)
		case want:
			optional = append(optional, capability)
		}
	}
	sort.Strings(required)
	sort.Strings(optional)
	return required, optional
}

// nearDiscovery reports whether a discovery word ("discover upstreams from
// Kubernetes", "Kubernetes for service discovery") sits within three words of
// words[at] in the same clause. Another provider's discovery ("DNS discovery
// in Kubernetes", "Consul discovery on Kubernetes") does not count.
func nearDiscovery(words []string, at int) bool {
	found := false
	for _, step := range []int{-1, 1} {
		for j := at + step; j >= 0 && j < len(words) && abs(j-at) <= 3; j += step {
			if words[j] == "." || words[j] == "," || words[j] == "and" {
				break
			}
			if in(discoveryProviders, words[j]) {
				return false
			}
			if strings.HasPrefix(words[j], "discover") && !providedBy(words, j) {
				found = true
			}
		}
	}
	return found
}

// providedBy reports whether another provider names the discovery word at
// words[at]: "Consul discovery", "Consul service discovery".
func providedBy(words []string, at int) bool {
	for j := at - 1; j >= 0 && j >= at-2; j-- {
		if in(discoveryProviders, words[j]) {
			return true
		}
	}
	return false
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// excludedCapabilities lists the capabilities the question names only to
// exclude them ("a reverse proxy without WAF").
func excludedCapabilities(question string) []string {
	words := questionWords(question)
	excluded := exclusionMask(words)
	required, optional := capabilityMentions(question)
	var out []string
	for capability, names := range capabilityWords {
		if slices.Contains(required, capability) || slices.Contains(optional, capability) {
			continue
		}
		for _, name := range names {
			for i := range words {
				if excluded[i] && phraseAt(words, i, name) && !slices.Contains(out, capability) {
					out = append(out, capability)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// withoutGated drops the sources gated on any of the capabilities, so a
// follow-up does not lead back to a feature an earlier turn excluded.
func withoutGated(ranked []scoredTopic, capabilities []string) []scoredTopic {
	if len(capabilities) == 0 {
		return ranked
	}
	return slices.DeleteFunc(slices.Clone(ranked), func(candidate scoredTopic) bool {
		return gatedOn(candidate.topic, capabilities)
	})
}

// phraseAt reports whether name occurs at words[at], word by word after
// folding inflections, so "WAFs" and "web application firewalls" match.
func phraseAt(words []string, at int, name []string) bool {
	if len(name) == 0 || at+len(name) > len(words) {
		return false
	}
	for k, word := range name {
		if stem(words[at+k]) != stem(word) {
			return false
		}
	}
	return true
}

var (
	// noPrefix and freeSuffix read "no-WAF" and "WAF-free" as "without WAF".
	noPrefix = regexp.MustCompile(`\bno-([a-z0-9/]+)`)
	// slashPair splits "WAF/WASM" into a list; "http/3" and paths stay.
	slashPair   = regexp.MustCompile(`\b([a-z0-9]+)/([a-z0-9]+)\b`)
	freeSuffix  = regexp.MustCompile(`\b([a-z0-9/]+)-(?:free|less)\b`)
	nonWord     = regexp.MustCompile(`[^a-z0-9/',.]+`)
	ellipsis    = regexp.MustCompile(`\.{2,}|…`)
	clauseBreak = regexp.MustCompile(`[;.?!:]+`)
	parenOpen   = regexp.MustCompile(`\(`)
	parenClose  = regexp.MustCompile(`\)`)
	listComma   = regexp.MustCompile(`,+`)
)

// capabilityWords holds capabilityNames split like questionWords, for
// literal matching.
var capabilityWords = map[string][][]string{}

func init() {
	for capability, names := range capabilityNames {
		for _, name := range names {
			capabilityWords[capability] = append(capabilityWords[capability], questionWords(name))
		}
	}
}

// questionWords splits a question into lowercase words, keeping "," for
// lists and "." for every other clause break that ends a clause.
func questionWords(question string) []string {
	text := strings.NewReplacer("’", "'", "‘", "'").Replace(strings.ToLower(question))
	text = strings.ReplaceAll(text, "&", " and ")
	text = slashPair.ReplaceAllStringFunc(text, func(pair string) string {
		left, right, _ := strings.Cut(pair, "/")
		if capabilityWord(left) && capabilityWord(right) {
			return left + " or " + right
		}
		return pair
	})
	text = noPrefix.ReplaceAllString(text, "without $1 ,")
	text = freeSuffix.ReplaceAllString(text, "without $1 ,")
	// An ellipsis is a pause, not a clause break: "without WAF... or WASM".
	text = ellipsis.ReplaceAllString(text, " ")
	text = clauseBreak.ReplaceAllString(text, " . ")
	// ".." and "..." mark an opening and a closing parenthesis: they survive
	// nonWord and cannot come from the question, whose dots are already
	// single breaks.
	text = parenOpen.ReplaceAllString(text, " .. ")
	text = parenClose.ReplaceAllString(text, " ... ")
	text = listComma.ReplaceAllString(text, " , ")
	words := strings.Fields(nonWord.ReplaceAllString(text, " "))
	kept := make([]string, 0, len(words))
	for i := 0; i < len(words); i++ {
		switch w := words[i]; w {
		case "..":
			end := i + 1
			for end < len(words) && words[end] != "." && words[end] != ".." && words[end] != "..." {
				end++
			}
			inner, closed := words[i+1:end], end < len(words) && words[end] == "..."
			switch {
			case isCapabilityList(inner, true) || isExclusionState(inner):
				// The parenthesis carries on the clause: "without WAF (or
				// WASM)", "with WAF (and WASM) disabled", "with WAF
				// (disabled)".
				kept = append(kept, inner...)
				if closed {
					end++
				}
			case len(inner) > 1 && inner[0] == "no" && isCapabilityList(inner[1:], false):
				// "a reverse proxy (no WAF)" reads "without WAF".
				kept = append(append(append(kept, "without"), inner[1:]...), ".")
				if closed {
					end++
				}
			case len(inner) > 0 && phraseIn(inner, 0, optionalTails) == len(inner):
				// "with WAF (if available)" keeps the tail on its list.
				kept = append(kept, inner...)
				if closed {
					end++
				}
			case len(inner) > 0 && afterCue(kept) && isModifiedCapabilityList(inner):
				// "without (WAF)", "without (the) WAF" continue the cue.
				kept = append(kept, inner...)
				if closed {
					end++
				}
			default:
				if n := capabilityListLen(inner); n > 0 && n < len(inner) && isExclusionState(inner[n:]) {
					// "a reverse proxy (WAF disabled)" reads "without WAF".
					kept = append(append(append(kept, "without"), inner[:n]...), ".")
					if closed {
						end++
					}
				} else if excluded := parenExclusion(inner); excluded != nil {
					// "(no WASM plugins)", "(both WAF and WASM disabled)",
					// "(no WAF, no WASM)" read "without ...".
					kept = append(append(append(kept, "without"), excluded...), ".")
					if closed {
						end++
					}
				} else {
					kept = append(kept, ".")
					end = i + 1
				}
			}
			i = end - 1
		case ".", "...":
			// Nothing inside a parenthesis joins the clause outside it
			// unless it continued the clause above.
			if w == "." && i+1 < len(words) && continuesSentence(words, i) {
				continue
			}
			kept = append(kept, ".")
		default:
			kept = append(kept, w)
		}
	}
	return kept
}

// continuesSentence reports whether the sentence break at words[at]
// continues the list before it: only "nor", or "or" and a capability that
// ends the sentence ("Without WAF. Nor WASM.", "Without WAF. Or
// WebAssembly."). "And HTTP/3 too?" or "Removed services still get traffic"
// starts a new question.
func continuesSentence(words []string, at int) bool {
	switch words[at+1] {
	case "nor":
		return true
	case "or":
		n := capabilityAt(words, at+2)
		end := at + 2 + n
		return n > 0 && (end == len(words) || words[end] == "." || words[end] == ".." || words[end] == "..." || words[end] == ",")
	}
	return false
}

// capabilityListLen returns how many leading words form a list of
// capabilities ("WAF", "WAF and WASM", "WAF, WASM or zstd"), or 0.
func capabilityListLen(words []string) int {
	at, end := 0, 0
	for at < len(words) {
		n := capabilityAt(words, at)
		if n == 0 {
			break
		}
		at += n
		end = at
		if at < len(words) && in(exclusionLists, words[at]) {
			at++
			continue
		}
		break
	}
	return end
}

// isCapabilityList reports whether words are exactly a list of capabilities,
// led by a list word when continuing one ("or WASM", "and zstd").
func isCapabilityList(words []string, continuing bool) bool {
	if continuing {
		if len(words) < 2 || !in(exclusionLists, words[0]) || words[0] == "," {
			return false
		}
		words = words[1:]
	}
	return len(words) > 0 && capabilityListLen(words) == len(words)
}

// afterCue reports whether kept ends in an exclusion cue, perhaps followed
// by modifiers: "without", "rather than the".
func afterCue(kept []string) bool {
	end := len(kept)
	for end > 0 && in(exclusionModifiers, kept[end-1]) {
		end--
	}
	for _, cue := range exclusionCues {
		if end >= len(cue) && slices.Equal(kept[end-len(cue):end], cue) {
			return true
		}
	}
	return false
}

// isModifiedCapabilityList reports whether words are only modifiers ("the")
// or a list of capabilities that modifiers may lead ("the WAF").
func isModifiedCapabilityList(words []string) bool {
	at := 0
	for at < len(words) && in(exclusionModifiers, words[at]) {
		at++
	}
	return at == len(words) || capabilityListLen(words[at:]) == len(words)-at
}

// parenListLeads may open a parenthesised list of exclusions.
var parenListLeads = wordSet("both all neither")

// parenExclusion reads a parenthesis that switches every capability it names
// off, each item perhaps led by "no", completed by a feature noun and
// followed by a state, which also covers the unmarked items before it: "no
// WASM plugins", "WAF disabled, WASM disabled", "both WAF and WASM
// disabled", "neither WAF nor WASM". It returns the capabilities joined by
// "or", or nil.
func parenExclusion(words []string) []string {
	at, all := 0, false
	if at < len(words) && in(parenListLeads, words[at]) {
		all = words[at] == "neither"
		at++
	}
	var out []string
	pending, marked, carry := 0, 0, false
	for at < len(words) {
		no := words[at] == "no"
		if no {
			at++
		}
		for at < len(words) && in(exclusionModifiers, words[at]) {
			at++
		}
		n := capabilityAt(words, at)
		if n == 0 {
			return nil
		}
		if len(out) > 0 {
			out = append(out, "or")
		}
		out = append(out, words[at:at+n]...)
		at += n
		for at < len(words) && in(exclusionTail, words[at]) {
			out = append(out, words[at])
			at++
		}
		state := at
		for state < len(words) && !in(exclusionLists, words[state]) {
			state++
		}
		switch {
		case state > at && !isExclusionState(words[at:state]):
			return nil
		case state > at:
			marked += pending + 1
			pending, carry = 0, false
		case no || all || carry:
			// "no" covers the list it leads, as "(no WAF or WASM)" does:
			// "no WAF or WASM plugins".
			marked++
			carry = state < len(words)
		default:
			pending++
			carry = false
		}
		at = state
		if at < len(words) {
			at++
			if at == len(words) {
				return nil
			}
		}
	}
	if pending > 0 || marked == 0 {
		return nil
	}
	return out
}

// isExclusionState reports whether words are only a state that switches a
// capability off: "disabled", "turned off", "not enabled", "both off".
func isExclusionState(words []string) bool {
	off := false
	for _, w := range words {
		switch {
		case in(exclusionStates, w) || in(exclusionNegations, w):
			off = true
		case in(exclusionStateVerbs, w) || in(exclusionStateLinks, w) || in(exclusionOnStates, w) || w == "to":
		default:
			return false
		}
	}
	return off
}

// capabilityWord reports whether word alone names a capability.
func capabilityWord(word string) bool {
	for _, names := range capabilityNames {
		for _, name := range names {
			if !strings.ContainsAny(name, " /.") && stem(name) == stem(word) {
				return true
			}
		}
	}
	return false
}

// exclusionCues mark the capabilities that follow as something the operator
// wants to avoid.
var exclusionCues = [][]string{
	{"without"}, {"avoid"}, {"avoiding"}, {"except"}, {"excluding"}, {"instead", "of"}, {"rather", "than"},
	{"neither"}, {"not", "use"}, {"not", "using"}, {"don't", "use"}, {"dont", "use"}, {"no", "need", "for"},
	{"don't", "want"}, {"dont", "want"}, {"not", "want"}, {"don't", "need"}, {"dont", "need"}, {"not", "need"},
	{"with", "no"}, {"using", "no"}, {"with", "disabled"}, {"with", "deactivated"},
	{"don't", "have"}, {"dont", "have"}, {"not", "have"}, {"doesn't", "have"}, {"doesnt", "have"},
	{"don't", "include"}, {"doesn't", "include"}, {"doesnt", "include"}, {"not", "include"},
}

var (
	// exclusionModifiers may sit between a cue or list separator and the
	// excluded capability: "without the optional WebAssembly plugins".
	exclusionModifiers = wordSet("a an the any my our its either both optional extra external additional " +
		"separate built-in builtin")
	// exclusionVerbs may also sit there after a cue or "or"/"nor": "without
	// enabling WAF or loading WASM". After "," or "and" they start a new
	// clause: "without WAF, using WebAssembly instead".
	exclusionVerbs = wordSet("use using enable enabling enabled load loading install installing add adding " +
		"turn turning on compile compiling build building need needing to having requiring require relying rely " +
		"depending depend for")
	// exclusionTail are feature nouns that complete an excluded capability:
	// "WebAssembly plugins", "WAF rules".
	exclusionTail = wordSet("plugin plugins module modules support filter filters extension extensions runtime " +
		"runtimes rule rules ruleset rulesets engine engines feature features integration compression discovery " +
		"endpoints certificates certificate exporter exporters traces tracing metrics sink sinks protection automation " +
		"extras")
	// exclusionLists continue an exclusion to the next capability: "without
	// WAF or WebAssembly", "neither WAF nor WASM".
	exclusionLists = wordSet(", or and nor")
	// exclusionStateOpeners start a list that a following state switches off:
	// "with WAF disabled", "while leaving WAF disabled", "keeping WASM off",
	// "when WAF is disabled". Without an opener ("Why is WAF disabled?",
	// "How do I get WAF disabled?") the question still asks about WAF.
	exclusionStateOpeners = wordSet("with while whilst leaving leave keeping keep having when but , and")
	// exclusionMainVerbs open a state only after another clause: "How do I
	// keep WAF off for /health?" asks how to configure WAF, while "proxy and
	// keep WAF off" excludes it.
	exclusionMainVerbs = wordSet("leaving leave keeping keep having")
	// exclusionMainSubjects make a following exclusionMainVerbs the
	// question's own verb.
	exclusionMainSubjects = wordSet("i we you to")
	// exclusionRequestVerbs ask for something a pronoun names: "I don't
	// have WAF enabled, how do I turn it on?" asks about WAF after all.
	exclusionRequestVerbs = wordSet("turn switch enable get add install compile build use activate load")
	exclusionPronouns     = wordSet("it them one")
	// exclusionPronounParticles may complete the request: "turn it on".
	exclusionPronounParticles = wordSet("on up back in enabled working")
	// qualifiedNouns are what a question can ask about a feature while
	// naming it after an exclusion cue: "avoid ACME rate limits".
	qualifiedNouns = wordSet("rate limits limit timeouts timeout errors error failures failure issues problems " +
		"bugs crashes outages outage delays delay retries quotas quota penalties warnings conflicts positives churn " +
		"overhead downtime interruptions interruption latency spikes spike lag backpressure resets drops leaks leak " +
		"expiry regressions hangs stalls slowdowns overload breakage misconfiguration noise alerts lockups loops " +
		"disruption disruptions")
	// problemGerunds are what a feature does wrong: "avoid WAF blocking
	// uploads" asks about WAF, while any other gerund is the operator's own
	// action ("avoiding Brotli serving gzip", "avoiding Brotli during …").
	problemGerunds = wordSet("blocking rejecting denying refusing flagging dropping breaking crashing failing " +
		"slowing stalling hanging leaking throttling interfering misfiring triggering truncating corrupting " +
		"overloading resetting timing returning erroring panicking choking")
	// dependencyNouns complete an excluded feature as something to drop:
	// "avoid a Consul dependency", "avoid WASM lock-in".
	dependencyNouns = wordSet("dependency dependencies requirement requirements reliance lock lock-in lockin")
	// nounBreaks end the noun phrase after an excluded feature: "without
	// Consul yet, how do I fix errors?" and "without WAF just rate limits"
	// exclude the feature.
	nounBreaks = wordSet("how what why where when which who do does did i we you they it to for and or but so " +
		"yet first today now still please if while with without in on at of by via through using just only " +
		"instead entirely completely altogether my our your the a an is are be can could should would will " +
		"enabled disabled installed compiled built support")
	// exclusionSubjects are feature nouns that name the subject rather than
	// the excluded capability: "without Brotli compression" still asks about
	// compression.
	exclusionSubjects = wordSet("compression discovery certificates certificate endpoints")
	// behaviourClauseStarts end a backward scan for the clause a "not use"
	// cue sits in.
	behaviourClauseStarts = wordSet(". , when while if and but without so")
	// behaviourCopulas open a question about a subject's state: "Are
	// clients not using HTTP/3?"
	behaviourCopulas = wordSet("is are was were isn't aren't")
	// discoveryProviders name a discovery mechanism other than Kubernetes:
	// "Consul discovery on Kubernetes" runs on Kubernetes without needing
	// Kubernetes discovery.
	discoveryProviders = wordSet("dns srv dns_srv consul static")
	// exclusionStates switch off the capabilities an opener names before them.
	exclusionStates = wordSet("disabled off removed excluded deactivated unused")
	// exclusionStateVerbs may precede a state: "with WAF turned off", "with
	// WAF set to off".
	exclusionStateVerbs = wordSet("turned switched kept left set")
	// exclusionStateLinks may sit between the list and its state: "with WAF
	// and WASM both disabled", "with WAF entirely off".
	exclusionStateLinks = wordSet("both all each entirely fully completely is are being be still")
	// exclusionNegations turn an "on" state into an exclusion: "with WAF not
	// enabled", "with WASM never loaded".
	exclusionNegations = wordSet("not never isn't aren't wasn't weren't isnt arent")
	// exclusionOnStates are the states a negation switches off.
	exclusionOnStates = wordSet("enabled on used active activated installed configured loaded compiled included " +
		"available present")
)

// exclusionMask marks the words of each exclusion: the cue, its modifiers,
// every excluded capability with its feature nouns, and the list words
// between them. An exclusion ends at the first word that does not continue
// it, so "without WAF and with WebAssembly" excludes only WAF. A list after
// an opener and followed by a state ("with WAF disabled", "while leaving WAF
// off") is an exclusion too; "with or without WASM" is optional, not one.
func exclusionMask(words []string) []bool {
	mask := make([]bool, len(words))
	for i := 0; i < len(words); i++ {
		marked := -1
		// "with or without WASM" is optional and "not without WAF" requires it.
		if cue := cueAt(words, i); cue > 0 && (i < 2 || words[i-2] != "with" || words[i-1] != "or") &&
			(i < 1 || !in(exclusionNegations, words[i-1]) && words[i-1] != "no") {
			marked = capabilityList(words, i+cue, true)
			if modifiesNoun(words, i, marked) || describesBehaviour(words, i) {
				marked = -1
			} else if marked > 0 && marked < len(words) && in(exclusionOnStates, words[marked]) {
				marked++ // "without WAF enabled"
			}
		} else if in(exclusionStateOpeners, words[i]) &&
			(!in(exclusionMainVerbs, words[i]) || i > 0 && !in(exclusionMainSubjects, words[i-1])) {
			marked = switchedOff(words, capabilityList(words, i+1, false))
		}
		if marked > i && requestsPronoun(words, marked) {
			// The operator describes a feature they lack and then asks for it.
			marked = -1
		}
		for j := i; j < marked; j++ {
			mask[j] = true
		}
		i = max(i, marked-1)
	}
	return mask
}

// capabilityList returns the end of the capability list starting at
// words[end], with modifiers (and, if verbs, usage verbs) before each
// capability, or -1 when no capability starts there.
func capabilityList(words []string, end int, verbs bool) int {
	marked := -1
	clause, commas := false, false
	for {
		at := end
		for at < len(words) && at-end < 4 &&
			(in(exclusionModifiers, words[at]) || verbs && in(exclusionVerbs, words[at])) {
			at++
		}
		n := capabilityAt(words, at)
		if n == 0 {
			return marked
		}
		at += n
		for at < len(words) && (in(exclusionTail, words[at]) || in(dependencyNouns, words[at])) {
			at++
		}
		// After a bare comma the next capability continues the list only
		// where the list goes on or ends with it: "without WAF, WASM or
		// Brotli" lists, while "We don't use WAF, WASM plugins are what we
		// need" starts a clause about WASM. A ", and" after a single item
		// joins a new clause ("optionally with WAF, and WASM plugins").
		if marked >= 0 && clause && !listEnds(words, at) {
			return marked
		}
		marked = at
		verbs = false
		for end = at; end < len(words) && in(exclusionLists, words[end]); end++ {
			verbs = verbs || words[end] == "or" || words[end] == "nor"
		}
		if end == at {
			return marked
		}
		comma := slices.Contains(words[at:end], ",")
		if comma && !verbs && !commas && slices.Contains(words[at:end], "and") {
			return marked
		}
		clause = comma && !verbs && !slices.Contains(words[at:end], "and")
		commas = commas || comma
	}
}

// modifiesNoun reports whether the excluded list ending at words[end] only
// qualifies the noun after it, so the feature is the subject. After "avoid"
// any plain noun does: "avoid ACME rate limits", "avoid WAF latency", "avoid
// WASM memory leaks" ask about the feature. After "without" or "no" only a
// problem noun or problem verb does, possibly after a few plain nouns
// ("without WAF rules engine errors", "without ACME failing"); "without
// OpenTelemetry traces", "without Consul yet" and "without WAF using rate
// limits" exclude the feature.
func modifiesNoun(words []string, cue, end int) bool {
	if end < 0 || end >= len(words) {
		return false
	}
	if words[cue] == "avoid" || words[cue] == "avoiding" {
		// "avoid WAF blocking uploads": the feature acts, so it is the subject.
		w := words[end]
		return in(problemGerunds, w) || plainNoun(w)
	}
	if in(problemGerunds, words[end]) {
		// "without ACME failing": the feature acts, as after "avoid".
		return true
	}
	for i := end; i < len(words) && i <= end+3 && plainNoun(words[i]); i++ {
		if in(qualifiedNouns, words[i]) {
			return true
		}
	}
	return false
}

// plainNoun reports whether w can be part of a noun phrase: not a stopword,
// gerund, list word, verb, state or other break word.
func plainNoun(w string) bool {
	if _, stop := stopwords[w]; stop || len(w) < 2 || strings.ContainsAny(w, "'.,") ||
		strings.HasSuffix(w, "ing") || in(nounBreaks, w) || in(exclusionLists, w) || in(exclusionVerbs, w) ||
		in(exclusionStates, w) || in(exclusionOnStates, w) || in(exclusionStateVerbs, w) ||
		in(exclusionStateLinks, w) || in(exclusionNegations, w) {
		return false
	}
	return w[0] >= 'a' && w[0] <= 'z' || w[0] >= '0' && w[0] <= '9'
}

// describesBehaviour reports whether the "not use" cue at words[at] describes
// what something else does rather than what the operator wants: "Why is my
// browser not using HTTP/3?" and "Why are clients not using QUIC?" ask about
// HTTP/3, while "How do I proxy, not using WAF?" excludes it.
func describesBehaviour(words []string, at int) bool {
	if words[at] != "not" {
		return false
	}
	start := at
	for start > 0 && !in(behaviourClauseStarts, words[start-1]) {
		start--
	}
	switch {
	case words[start] == "why":
		return true
	case in(behaviourCopulas, words[start]):
		return start+1 < at && !in(exclusionMainSubjects, words[start+1]) && words[start+1] != "it"
	}
	return false
}

// listEnds reports whether a capability list item ending at words[at] is
// followed by another list word or the end of its clause.
func listEnds(words []string, at int) bool {
	return at >= len(words) || words[at] == "." || in(exclusionLists, words[at])
}

// switchedOff returns the end of the state that switches off the list ending
// at words[end] ("disabled", "both turned off", "not enabled"), or -1.
func switchedOff(words []string, end int) int {
	if end < 0 {
		return -1
	}
	at := end
	for at < len(words) && at-end < 2 && in(exclusionStateLinks, words[at]) {
		at++
	}
	negated := at < len(words) && in(exclusionNegations, words[at])
	if negated {
		at++
	}
	if at < len(words) && in(exclusionStateVerbs, words[at]) {
		at++
		if at < len(words) && words[at] == "to" {
			at++
		}
	}
	if at < len(words) && (negated && in(exclusionOnStates, words[at]) || !negated && in(exclusionStates, words[at])) {
		return at + 1
	}
	return -1
}

// requestsPronoun reports whether words after from ask for a pronoun ("turn
// it on", "get them", "enable one") before naming another capability the
// pronoun could stand for ("We don't use WAF, WASM is what we need. How do I
// load one?").
func requestsPronoun(words []string, from int) bool {
	for i := from; i+1 < len(words); i++ {
		if capabilityAt(words, i) > 0 {
			return false
		}
		if !in(exclusionRequestVerbs, words[i]) {
			continue
		}
		next := i + 1
		for next < len(words) && in(exclusionModifiers, words[next]) {
			next++
		}
		if next < len(words) && in(exclusionPronouns, words[next]) {
			// Only a pronoun that ends the request stands for the feature:
			// "get it to compress responses" or "add them to a pool" means
			// something else.
			end := next + 1
			if end < len(words) && in(exclusionPronounParticles, words[end]) {
				end++
			}
			return end >= len(words) || words[end] == "." || words[end] == ","
		}
	}
	return false
}

func cueAt(words []string, at int) int {
	return phraseIn(words, at, exclusionCues)
}

// capabilityAt returns the length of the longest capability name starting
// at words[at], or 0.
func capabilityAt(words []string, at int) int {
	best := 0
	for _, names := range capabilityWords {
		for _, name := range names {
			if len(name) > best && phraseAt(words, at, name) {
				best = len(name)
			}
		}
	}
	return best
}

// optionalCues mark the capabilities that follow as wanted only where the
// build has them: "optionally with WAF", "with or without WASM".
var optionalCues = [][]string{
	{"optionally"}, {"ideally"}, {"preferably"}, {"with", "or", "without"}, {"if", "possible"},
	{"where", "possible"},
}

// optionalTails follow a capability list wanted only where the build has
// it: "WAF if available", "WASM plugins where supported".
var optionalTails = [][]string{
	{"if", "available"}, {"if", "possible"}, {"if", "supported"}, {"if", "compiled"}, {"if", "included"},
	{"if", "present"}, {"where", "available"}, {"where", "supported"}, {"when", "available"},
	{"when", "supported"},
}

// optionalMask marks the capabilities named as optional, before a cue's list
// ("optionally with WAF or WASM") or ending in a tail ("WAF if available").
func optionalMask(words []string) []bool {
	mask := make([]bool, len(words))
	mark := func(from, to int) {
		for j := from; j < to; j++ {
			mask[j] = true
		}
	}
	for i := 0; i < len(words); i++ {
		if cue := phraseIn(words, i, optionalCues); cue > 0 {
			at := i + cue
			if at < len(words) && (words[at] == "with" || words[at] == "and" || words[at] == ",") {
				at++
			}
			if end := capabilityList(words, at, true); end > 0 {
				mark(i, end)
				i = end - 1
				continue
			}
		}
		if capabilityAt(words, i) == 0 {
			continue
		}
		if end := capabilityList(words, i, false); end > 0 && phraseIn(words, end, optionalTails) > 0 && addsOn(words, i, end+phraseIn(words, end, optionalTails)) {
			// The tail goes with its list, so a missing capability's
			// "if available" cannot select a page of its own.
			end += phraseIn(words, end, optionalTails)
			// So do the words joining it ("as well as WAF if available"):
			// "well" alone would select ACME's /.well-known/ pages.
			from := i
			for from > 0 && joinerOrStop(words[from-1]) {
				from--
			}
			mark(from, end)
			i = end - 1
		}
	}
	return mask
}

// subjectLeads may open a question without naming its subject: "How do I
// configure WAF if possible?" asks about WAF itself.
var subjectLeads = wordSet("configure configuring enable enabling set setup install installing add adding " +
	"turn turning activate activating run running start starting deploy deploying load loading allow " +
	"support put write create apply switch wire hook plug keep tune tuning harden hardening debug debugging " +
	"monitor monitoring serve serving troubleshoot test testing secure use using manage update upgrade " +
	"disable remove check verify protect customize optimize migrate integrate combine build get getting " +
	"started begin beginning")

// addsOn reports whether the capability at words[at] is added to a subject
// the clause joins it to ("HTTP/3 with WAF if available", "a reverse
// proxy behind WAF if available"), rather than being the subject ("How do I
// configure WAF if possible?"). A fragment that opens its sentence adds to
// the sentence before: "How do I set up HTTP/3? WAF if available." One
// fronted by a joiner adds to the subject its clause names after the tail:
// "With WAF if available, how do I configure caching?"
func addsOn(words []string, at, end int) bool {
	start := clauseStart(words, at)
	if joinsSubject(words[start:at]) {
		return true
	}
	if joinerBefore(words[start:at]) && namesSubject(words[end:clauseEnd(words, end)]) {
		return true
	}
	for i := start; i < at; i++ {
		if !in(exclusionModifiers, words[i]) {
			return false
		}
	}
	return start > 0 && namesSubject(words[clauseStart(words, start-1):start-1])
}

// addOnJoiners attach what follows to a subject named before them.
// "front", "top", "well" and "addition" end "in front of", "on top of", "as
// well as" and "in addition to".
var addOnJoiners = wordSet("with using behind plus including via through alongside by besides front top well addition")

// joinerBefore reports whether a joining word precedes the capability, past
// stopwords only: "with WAF", "behind a WAF".
func joinerBefore(words []string) bool {
	for i := len(words) - 1; i >= 0; i-- {
		if in(addOnJoiners, words[i]) {
			return true
		}
		if _, stop := stopwords[words[i]]; !stop {
			return false
		}
	}
	return false
}

// subjectWord reports whether w can name a subject: not a stopword, except
// "jul" ("How do I run Jul behind a WAF if available?").
func subjectWord(w string) bool {
	_, stop := stopwords[w]
	return !stop || w == "jul"
}

func joinerOrStop(w string) bool {
	return !subjectWord(w) || in(addOnJoiners, w)
}

// joinsSubject reports whether the clause before a capability adds it to
// another subject: it names a capability, or a joining word, "and" or a comma
// follows a content word other than a subjectLeads verb ("a site behind a
// WAF", "caching and WAF"); "start using WAF" names no other subject. Verbs alone do not: "How do
// I tune and harden WAF rules if available?" and "How do I install, configure
// and enable WAF if available?" ask about WAF itself.
func joinsSubject(words []string) bool {
	content := 0
	for i, w := range words {
		if capabilityAt(words, i) > 0 {
			return true
		}
		if w == "and" || w == "," || in(addOnJoiners, w) {
			if content > 0 {
				return true
			}
			continue
		}
		if subjectWord(w) && !strings.ContainsRune(w, '\'') && !in(exclusionModifiers, w) && !in(subjectLeads, w) {
			content++
		}
	}
	return false
}

func clauseStart(words []string, at int) int {
	for at > 0 && words[at-1] != "." && words[at-1] != ".." && words[at-1] != "..." {
		at--
	}
	return at
}

func clauseEnd(words []string, at int) int {
	for at < len(words) && words[at] != "." && words[at] != ".." && words[at] != "..." {
		at++
	}
	return at
}

// namesSubject reports whether words name a capability or a word other than
// a stopword, modifier or subjectLeads verb.
func namesSubject(words []string) bool {
	for i, w := range words {
		if capabilityAt(words, i) > 0 {
			return true
		}
		if !subjectWord(w) || w == "," || strings.ContainsRune(w, '\'') ||
			in(exclusionModifiers, w) || in(subjectLeads, w) {
			continue
		}
		return true
	}
	return false
}

// phraseIn returns the length of the first phrase occurring at words[at], or 0.
func phraseIn(words []string, at int, phrases [][]string) int {
	for _, phrase := range phrases {
		if at+len(phrase) <= len(words) && slices.Equal(words[at:at+len(phrase)], phrase) {
			return len(phrase)
		}
	}
	return 0
}

// withoutExclusions drops each exclusion of an optional capability, so "How
// do I configure a reverse proxy without using WebAssembly?" is looked up as
// a reverse proxy question. It returns the question unchanged when nothing is
// excluded or nothing would be left.
func withoutExclusions(question string) string {
	return lookupQuestion(question, nil)
}

// lookupQuestion is the question retrieval ranks: without its exclusions
// and, when compiled is given, without optional mentions of capabilities
// this build lacks ("HTTP/3, optionally with WAF" is looked up as an HTTP/3
// question on a build without WAF).
func lookupQuestion(question string, compiled map[string]bool) string {
	lookup, _ := lookupTerms(question, compiled)
	return lookup
}

// lookupTerms is lookupQuestion that also reports whether anything was left
// to look up: "Optionally with zstd?" on a build without zstd leaves nothing,
// and a follow-up like that is about the earlier turns alone.
func lookupTerms(question string, compiled map[string]bool) (string, bool) {
	return lookupWords(question, compiled, false)
}

// rankingTerms is the open-question lookup: an excluded feature's words stay,
// because they still describe the subject ("monitor latency without
// OpenTelemetry traces" is about tracing), while the pages that need the
// feature are dropped from the ranking instead.
func rankingTerms(question string, compiled map[string]bool) (string, bool) {
	return lookupWords(question, compiled, true)
}

func lookupWords(question string, compiled map[string]bool, keepExcluded bool) (string, bool) {
	words := questionWords(question)
	excluded := exclusionMask(words)
	if keepExcluded {
		for i := 0; i < len(words); i++ {
			if n := capabilityAt(words, i); excluded[i] && n > 0 {
				for j := i; j < i+n; j++ {
					excluded[j] = false
				}
				i += n - 1
			}
		}
	}
	if compiled != nil {
		optionalAt := optionalMask(words)
		// An optional span that names only missing capabilities is dropped
		// whole, cue included, so its leftover words ("optionally with")
		// cannot select a page of their own; one naming a compiled
		// capability keeps only the capability names, since "if available"
		// alone selects ACME's matrix.
		for i := 0; i < len(words); {
			if !optionalAt[i] {
				i++
				continue
			}
			end := i
			for end < len(words) && optionalAt[end] {
				end++
			}
			keep := namesCompiled(words[i:end], compiled)
			cue := phraseIn(words, i, optionalCues) > 0
			for j := i; j < end; j++ {
				if keep && (cue || capabilityAt(words, j) > 0) {
					if n := capabilityAt(words, j); n > 0 {
						j += n - 1
					}
					continue
				}
				excluded[j] = true
			}
			i = end
		}
		for i := range words {
			if !optionalAt[i] {
				continue
			}
			for capability, names := range capabilityWords {
				if compiled[capability] {
					continue
				}
				for _, name := range names {
					if len(name) == 1 && name[0] == "kubernetes" && !nearDiscovery(words, i) {
						continue
					}
					if phraseAt(words, i, name) {
						for k := range name {
							excluded[i+k] = true
						}
					}
				}
			}
		}
	}
	var kept []string
	changed := false
	for i := 0; i < len(words); i++ {
		switch {
		case excluded[i] && in(exclusionSubjects, words[i]):
			// "without Kubernetes discovery" still asks about discovery.
			kept = append(kept, words[i])
			changed = true
		case excluded[i]:
			changed = true
		case words[i] == "," || words[i] == ".":
		default:
			// A capability spelled out ("web application firewall") is also
			// looked up by its short name; its words apart ("a web server
			// through a firewall") stay ordinary words.
			kept = append(kept, words[i])
			if short, n := spelledOut(words, i); n > 0 {
				kept = append(append(kept, words[i+1:i+n]...), short...)
				i += n - 1
				changed = true
			}
		}
	}
	if !changed || len(kept) == 0 {
		return question, len(kept) > 0 || !changed
	}
	return strings.Join(kept, " "), true
}

// namesCompiled reports whether words name a capability compiled in.
func namesCompiled(words []string, compiled map[string]bool) bool {
	for i := range words {
		for capability, names := range capabilityWords {
			if !compiled[capability] {
				continue
			}
			for _, name := range names {
				if phraseAt(words, i, name) {
					return true
				}
			}
		}
	}
	return false
}

// spelledOut returns the short name of a capability whose multi-word name
// starts at words[at], with the length of that name, or 0.
func spelledOut(words []string, at int) ([]string, int) {
	for _, names := range capabilityWords {
		for _, name := range names[1:] {
			if len(name) > 1 && phraseAt(words, at, name) {
				return names[0], len(name)
			}
		}
	}
	return nil, 0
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
	// No source documents the capability on its own ("Kubernetes
	// discovery"); the build's capability list is the answer.
	return selection{missing: missing}, true
}

// coversCapabilities reports whether the sources are gated on every
// required capability, so they answer a question that depends on them.
func coversCapabilities(topics []corpusTopic, required []string) bool {
	for _, capability := range required {
		if !slices.ContainsFunc(topics, func(topic corpusTopic) bool {
			return slices.Contains(topic.Capabilities, capability)
		}) {
			return false
		}
	}
	return true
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

// compiledOptional lists the optional capabilities the build has.
func compiledOptional(optional []string, compiled map[string]bool) []string {
	var out []string
	for _, c := range optional {
		if compiled[c] {
			out = append(out, c)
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

// strayGated reports whether the pages needing missing are a stray match
// rather than the subject: fewer than two of the three best pages need them.
// "How do I proxy TCP?" ranks stream pages throughout; "How do I monitor
// latency?" ranks one HTTP/3 page above the metrics pages.
func strayGated(ranked []scoredTopic, missing []string) bool {
	gated := 0
	for _, candidate := range ranked[:min(3, len(ranked))] {
		if slices.ContainsFunc(candidate.topic.Capabilities, func(c string) bool { return slices.Contains(missing, c) }) {
			gated++
		}
	}
	return gated < 2
}
