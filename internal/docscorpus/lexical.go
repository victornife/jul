// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul || mcp

package docscorpus

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

var (
	tokenPattern = regexp.MustCompile(`[a-z0-9]+(?:[_.\-/][a-z0-9]+)*`)
	orPattern    = regexp.MustCompile(`(?i)\s+or\s+`)
	stopwords    = wordSet(`a about above after again all also am an and any are as at be because been
before being below between both but by can could did do does doing done down during each either else
ever every few for from further get gets got had has have having he her here hers how i if in into is
it its itself just me more most my myself no nor not now of off on once only or other our ours out
over own please same should so some such than that the their them then there these they this those
through to too under until up us very was we were what when where which while who whom why will with
would you your yours jul want need tell explain show use using way work works go even though make
happen happens like kind thing things possible possibly`)
	synonyms = buildSynonyms()
)

type SearchHit struct {
	Topic   Topic
	Excerpt string
	Score   float64
}

type SearchIndex struct {
	topics []searchTopic
	df     map[string]int
	avgLen float64
}

type searchPassage struct {
	text    string
	weights map[string]float64
	length  float64
}

type searchTopic struct {
	topic    Topic
	weights  map[string]float64
	length   float64
	passages []searchPassage
}

func NewSearchIndex(topics []Topic, questions ...Question) *SearchIndex {
	index := &SearchIndex{df: make(map[string]int)}
	topicIndices := make(map[string]int, len(topics))
	var totalLength float64
	for _, topic := range topics {
		item := searchTopic{
			topic:   cloneTopic(topic),
			weights: make(map[string]float64),
		}
		addTerms(item.weights, topic.ID, 5)
		addTerms(item.weights, topic.Heading, 3)
		addTerms(item.weights, topic.Content, 1)
		for _, text := range splitPassages(topic.Content) {
			weights := make(map[string]float64)
			addTerms(weights, text, 1)
			item.passages = append(item.passages, searchPassage{
				text:    text,
				weights: weights,
				length:  sumWeights(weights),
			})
		}
		topicIndices[topic.ID] = len(index.topics)
		index.topics = append(index.topics, item)
	}
	for _, question := range questions {
		for _, topicID := range question.Topics {
			topicIndex, ok := topicIndices[topicID]
			if !ok {
				continue
			}
			item := &index.topics[topicIndex]
			addTerms(item.weights, question.Text, 2)
			for _, keyword := range question.Keywords {
				addTerms(item.weights, keyword, 4)
			}
		}
	}
	for topicIndex := range index.topics {
		item := &index.topics[topicIndex]
		for term := range item.weights {
			index.df[term]++
		}
		item.length = sumWeights(item.weights)
		totalLength += item.length
	}
	if len(index.topics) > 0 {
		index.avgLen = totalLength / float64(len(index.topics))
	}
	return index
}

func (i *SearchIndex) Search(query string, maxResults int, compiled map[string]bool) ([]SearchHit, []string) {
	if i == nil || maxResults < 1 {
		return nil, nil
	}
	alternatives := orPattern.Split(query, -1)
	if len(alternatives) < 2 {
		return i.searchSingle(query, maxResults, compiled)
	}
	byTopic := make(map[string]SearchHit)
	missingSet := make(map[string]struct{})
	for _, alternative := range alternatives {
		hits, missing := i.searchSingle(alternative, maxResults, compiled)
		for _, hit := range hits {
			if current, ok := byTopic[hit.Topic.ID]; !ok || hit.Score > current.Score {
				byTopic[hit.Topic.ID] = hit
			}
		}
		for _, capability := range missing {
			missingSet[capability] = struct{}{}
		}
	}
	hits := make([]SearchHit, 0, len(byTopic))
	for _, hit := range byTopic {
		hits = append(hits, hit)
	}
	sort.Slice(hits, func(a, b int) bool {
		if hits[a].Score != hits[b].Score {
			return hits[a].Score > hits[b].Score
		}
		return hits[a].Topic.ID < hits[b].Topic.ID
	})
	if len(hits) > maxResults {
		hits = hits[:maxResults]
	}
	var missing []string
	for capability := range missingSet {
		missing = append(missing, capability)
	}
	sort.Strings(missing)
	return hits, missing
}

func (i *SearchIndex) searchSingle(query string, maxResults int, compiled map[string]bool) ([]SearchHit, []string) {
	excluded := ExcludedCapabilities(query)
	baseTerms := searchTerms(query)
	for _, capability := range excluded {
		for _, name := range capabilityNames[capability] {
			for _, term := range Tokenize(name) {
				delete(baseTerms, term)
			}
		}
	}
	if len(baseTerms) == 0 {
		return nil, nil
	}
	required := MissingCapabilities(NamedCapabilities(query), compiled)
	if len(required) > 0 {
		return nil, required
	}
	queryTerms := expandTerms(baseTerms)
	minimumCoverage := 0.6
	type scored struct {
		hit     SearchHit
		missing []string
	}
	var enabled, blocked []scored
	allMissing := make(map[string]struct{})
	for _, item := range i.topics {
		if GatedOn(item.topic, excluded) {
			continue
		}
		score := scoreSearch(item.weights, item.length, queryTerms, i.df, len(i.topics), i.avgLen)
		if score <= 0 || queryCoverage(item.weights, baseTerms) < minimumCoverage {
			continue
		}
		excerpt := bestPassage(item, queryTerms, i.df, len(i.topics), i.avgLen)
		if excerpt == "" {
			excerpt = item.topic.Content
		}
		hit := SearchHit{Topic: cloneTopic(item.topic), Excerpt: excerpt, Score: score}
		missing := MissingCapabilities(item.topic.Capabilities, compiled)
		if len(missing) > 0 {
			for _, capability := range missing {
				allMissing[capability] = struct{}{}
			}
			blocked = append(blocked, scored{hit: hit, missing: missing})
		} else {
			enabled = append(enabled, scored{hit: hit})
		}
	}
	sortScored := func(values []scored) {
		sort.Slice(values, func(a, b int) bool {
			if values[a].hit.Score != values[b].hit.Score {
				return values[a].hit.Score > values[b].hit.Score
			}
			return values[a].hit.Topic.ID < values[b].hit.Topic.ID
		})
	}
	sortScored(enabled)
	sortScored(blocked)

	var missing []string
	if len(allMissing) > 0 {
		missing = make([]string, 0, len(allMissing))
	}
	for capability := range allMissing {
		missing = append(missing, capability)
	}
	sort.Strings(missing)
	if len(enabled) > 0 {
		out := make([]SearchHit, 0, min(maxResults, len(enabled)))
		for _, candidate := range enabled[:min(maxResults, len(enabled))] {
			out = append(out, candidate.hit)
		}
		return out, nil
	}
	if len(blocked) == 0 {
		return nil, nil
	}
	return nil, missing
}

func searchTerms(query string) map[string]float64 {
	terms := countTerms(Tokenize(query))
	for _, action := range []string{"act", "jul:act", "enabl", "configur", "turn", "without"} {
		delete(terms, action)
	}
	return terms
}

func Tokenize(text string) []string {
	var out []string
	raws := tokenPattern.FindAllString(strings.ToLower(text), -1)
	for i, raw := range raws {
		if raw == "jul" && i+1 < len(raws) && !IsStopword(raws[i+1]) && len(raws[i+1]) > 1 {
			out = append(out, "jul:"+Stem(raws[i+1]))
		}
		parts := strings.FieldsFunc(raw, func(r rune) bool {
			return r == '_' || r == '.' || r == '-' || r == '/'
		})
		if len(parts) > 1 {
			out = append(out, raw)
		}
		for _, part := range parts {
			if IsStopword(part) || len(part) < 2 {
				continue
			}
			out = append(out, Stem(part))
		}
	}
	return out
}

func Stem(word string) string {
	w := strings.ToLower(word)
	if w == "" || w[0] >= '0' && w[0] <= '9' {
		return w
	}
	switch {
	case len(w) > 5 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 6 && strings.HasSuffix(w, "ions"):
		w = w[:len(w)-4]
	case len(w) > 6 && strings.HasSuffix(w, "ion"):
		w = w[:len(w)-3]
	case len(w) > 5 && strings.HasSuffix(w, "ing"):
		w = w[:len(w)-3]
	case len(w) > 4 && strings.HasSuffix(w, "ied"):
		w = w[:len(w)-3] + "y"
	case len(w) > 4 && strings.HasSuffix(w, "ed"):
		w = w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		w = w[:len(w)-1]
	}
	if len(w) > 4 && strings.HasSuffix(w, "e") {
		w = w[:len(w)-1]
	}
	return w
}

func IsStopword(word string) bool {
	_, ok := stopwords[strings.ToLower(word)]
	return ok
}

func Synonyms(term string) []string {
	return append([]string(nil), synonyms[term]...)
}

func CapabilityNames() map[string][]string {
	out := make(map[string][]string, len(capabilityNames))
	for capability, names := range capabilityNames {
		out[capability] = append([]string(nil), names...)
	}
	return out
}

func NamedCapabilities(question string) []string {
	normalized := normalizePhrase(question)
	if normalized == "" {
		return nil
	}
	var required []string
	for capability, names := range capabilityNames {
		for _, name := range names {
			phrase := normalizePhrase(name)
			if phrase == "" || !containsPhrase(normalized, phrase) {
				continue
			}
			if capability == "kubernetes" && (name == "kubernetes" || name == "kubernetes discovery") &&
				!kubernetesDiscoveryNamed(normalized) {
				continue
			}
			if excludedCapabilityMention(normalized, phrase) || optionalCapabilityMention(normalized, phrase) {
				continue
			}
			required = append(required, capability)
			break
		}
	}
	sort.Strings(required)
	return required
}

func ExcludedCapabilities(question string) []string {
	normalized := normalizePhrase(question)
	if normalized == "" {
		return nil
	}
	var excluded []string
	for capability, names := range capabilityNames {
		for _, name := range names {
			phrase := normalizePhrase(name)
			if phrase == "" || !containsPhrase(normalized, phrase) {
				continue
			}
			if excludedCapabilityMention(normalized, phrase) {
				excluded = append(excluded, capability)
				break
			}
		}
	}
	sort.Strings(excluded)
	return excluded
}

func TruncateUTF8(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	text = text[:maxBytes]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}

func countTerms(tokens []string) map[string]float64 {
	terms := make(map[string]float64, len(tokens))
	for _, term := range tokens {
		terms[term]++
	}
	return terms
}

func expandTerms(terms map[string]float64) map[string]float64 {
	expanded := make(map[string]float64, len(terms))
	for term, weight := range terms {
		expanded[term] += weight
		for _, synonym := range synonyms[term] {
			expanded[synonym] += weight * 0.6
		}
	}
	return expanded
}

func scoreSearch(weights map[string]float64, length float64, query map[string]float64, df map[string]int, count int, average float64) float64 {
	if count == 0 || average == 0 {
		return 0
	}
	var score float64
	for term, queryWeight := range query {
		tf := weights[term]
		if tf == 0 {
			continue
		}
		idf := math.Log(1 + (float64(count-df[term])+0.5)/(float64(df[term])+0.5))
		normalization := tf + 1.2*(1-0.75+0.75*length/average)
		score += idf * tf * 2.2 / normalization * queryWeight
	}
	return score
}

func queryCoverage(weights, query map[string]float64) float64 {
	var total, matched float64
	for term, weight := range query {
		total += weight
		if weights[term] > 0 {
			matched += weight
		}
	}
	if total == 0 {
		return 0
	}
	return matched / total
}

func bestPassage(item searchTopic, query map[string]float64, df map[string]int, count int, average float64) string {
	bestScore := 0.0
	best := ""
	for _, passage := range item.passages {
		score := scoreSearch(passage.weights, passage.length, query, df, count, average)
		if score > bestScore {
			bestScore, best = score, passage.text
		}
	}
	return best
}

func splitPassages(content string) []string {
	lines := strings.Split(content, "\n")
	var passages []string
	var current []string
	flush := func() {
		text := strings.TrimSpace(strings.Join(current, "\n"))
		if text != "" {
			passages = append(passages, text)
		}
		current = nil
	}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		current = append(current, line)
	}
	flush()
	if len(passages) == 0 && strings.TrimSpace(content) != "" {
		return []string{strings.TrimSpace(content)}
	}
	return passages
}

func addTerms(weights map[string]float64, text string, multiplier float64) {
	for _, term := range Tokenize(text) {
		weights[term] += multiplier
	}
}

func sumWeights(weights map[string]float64) float64 {
	var sum float64
	for _, weight := range weights {
		sum += weight
	}
	return sum
}

func wordSet(text string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, word := range strings.Fields(text) {
		set[word] = struct{}{}
	}
	return set
}

func buildSynonyms() map[string][]string {
	out := make(map[string][]string)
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
		head := Stem(group[0])
		for _, word := range group[1:] {
			out[head] = append(out[head], Stem(word))
		}
	}
	return out
}

func normalizePhrase(value string) string {
	var builder strings.Builder
	space := true
	for _, r := range strings.ToLower(value) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			builder.WriteRune(r)
			space = false
		} else if !space {
			builder.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(builder.String())
}

func containsPhrase(text, phrase string) bool {
	return strings.Contains(" "+text+" ", " "+phrase+" ")
}

func containsAnyPhrase(text string, phrases ...string) bool {
	for _, phrase := range phrases {
		if containsPhrase(text, normalizePhrase(phrase)) {
			return true
		}
	}
	return false
}

func kubernetesDiscoveryNamed(text string) bool {
	words := strings.Fields(text)
	for at, word := range words {
		if word != "kubernetes" {
			continue
		}
		discovery := -1
		for i, candidate := range words {
			if abs(i-at) > 4 {
				continue
			}
			if strings.HasPrefix(candidate, "discover") || candidate == "endpoint" ||
				candidate == "endpoints" || candidate == "upstream" || candidate == "upstreams" {
				discovery = i
				break
			}
		}
		if discovery < 0 {
			continue
		}
		otherProvider := false
		for i, candidate := range words {
			if abs(i-discovery) <= 3 && (candidate == "dns" || candidate == "consul") {
				otherProvider = true
				break
			}
		}
		if !otherProvider {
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

func excludedCapabilityMention(text, phrase string) bool {
	for offset := 0; offset < len(text); {
		relative := strings.Index(text[offset:], phrase)
		if relative < 0 {
			break
		}
		at := offset + relative
		prefix := strings.Fields(text[:at])
		preceding := strings.Join(prefix[max(0, len(prefix)-4):], " ")
		if containsAnyPhrase(preceding, "without", "exclude", "excluding", "except", "lack", "lacking", "no", "not", "disabled", "free") {
			return true
		}
		offset = at + len(phrase)
	}
	return false
}

func optionalCapabilityMention(text, phrase string) bool {
	at := strings.Index(text, phrase)
	if at < 0 {
		return false
	}
	prefix := strings.Fields(text[:at])
	suffix := strings.Fields(text[at+len(phrase):])
	preceding := strings.Join(prefix[max(0, len(prefix)-4):], " ")
	following := strings.Join(suffix[:min(4, len(suffix))], " ")
	if containsAnyPhrase(preceding, "optional", "optionally", "if available", "if possible") {
		return true
	}
	if !containsAnyPhrase(following, "if available") {
		return false
	}
	return containsAnyPhrase(preceding, "with", "behind", "plus", "including", "alongside", "as well as", "in addition to")
}

var capabilityNames = map[string][]string{
	"acme":         {"acme", "let's encrypt", "letsencrypt"},
	"brotli":       {"brotli"},
	"consul":       {"consul"},
	"console":      {"admin console", "admin console's"},
	"grpc":         {"transcoding", "transcode"},
	"http3":        {"http3", "http/3", "http 3", "quic"},
	"importer":     {"importer", "nginx import"},
	"kubernetes":   {"kubernetes", "kubernetes discovery", "kubernetes endpoints", "kubernetes service discovery", "kubernetes upstream", "kubernetes upstreams", "kubernetes provider", "endpointslice", "endpointslices", "discovery.kubernetes"},
	"otel":         {"otel", "opentelemetry", "otlp"},
	"stream_proxy": {"stream_proxy", "tcp proxy", "udp proxy", "l4 proxy"},
	"waf":          {"waf", "web application firewall", "coraza", "modsecurity"},
	"wasm_plugins": {"wasm", "webassembly"},
	"zstd":         {"zstd", "zstandard"},
}
