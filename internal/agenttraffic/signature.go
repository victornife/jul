// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package agenttraffic

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dunglas/httpsfv"
)

type result string

const (
	unsigned     result = "unsigned"
	verified     result = "verified"
	unconfigured result = "unconfigured_signer"
	invalid      result = "invalid"
	unavailable  result = "unavailable"
)

const maxSignatureHeaders = 8192

type receivedTarget struct {
	url        url.URL
	requestURI string
}
type receivedTargetKey struct{}

// PreserveTarget saves the received request target before route normalization.
// The caller invokes it only on a listener serving a configured agent policy.
func PreserveTarget(r *http.Request) *http.Request {
	if !hasSignatureAgent(r.Header) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), receivedTargetKey{}, receivedTarget{url: *r.URL, requestURI: r.RequestURI}))
}

func hasSignatureAgent(h http.Header) bool {
	return len(h.Values("Signature-Agent")) != 0
}

type publicKeys map[string]ed25519.PublicKey
type keyLookup func(directory, keyID string, now time.Time) (ed25519.PublicKey, result)

func thumbprint(public []byte) string {
	x := base64.RawURLEncoding.EncodeToString(public)
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + x + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func verifyRequest(r *http.Request, now time.Time, lookup keyLookup) result {
	if !hasSignatureAgent(r.Header) {
		return unsigned
	}
	signatures := r.Header.Values("Signature")
	inputs := r.Header.Values("Signature-Input")
	agents := r.Header.Values("Signature-Agent")
	size := 0
	for _, values := range [][]string{signatures, inputs, agents} {
		for _, line := range values {
			size += len(line) + 1
			if size > maxSignatureHeaders {
				return invalid
			}
		}
	}
	sig, err := signatureDictionary(signatures)
	if err != nil {
		return invalid
	}
	input, err := signatureDictionary(inputs)
	if err != nil {
		return invalid
	}
	directories, err := signatureDictionary(agents)
	legacy := err != nil && len(agents) == 1 && strings.HasPrefix(strings.TrimSpace(agents[0]), `"`)
	if legacy {
		item, itemErr := httpsfv.UnmarshalItem(agents)
		if itemErr != nil || len(item.Params.Names()) != 0 || len(input.Names()) != 1 {
			return invalid
		}
		directories = httpsfv.NewDictionary()
		directories.Add(input.Names()[0], item)
	} else if err != nil {
		return invalid
	}

	if len(input.Names()) > 8 || len(sig.Names()) > 8 || len(directories.Names()) > 8 {
		return invalid
	}
	status := unsigned
	verifiedDirectory := ""
	for _, label := range directories.Names() {
		member, exists := input.Get(label)
		spec, ok := member.(httpsfv.InnerList)
		if !exists || !ok {
			status = combineResult(status, invalid)
			continue
		}
		tag, _ := spec.Params.Get("tag")
		if tag != "web-bot-auth" && (!legacy || tag != "webbotauth") {
			status = combineResult(status, invalid)
			continue
		}
		dir, outcome := verifySignature(r, now, label, spec, sig, directories, legacy, lookup)
		if outcome == verified {
			if verifiedDirectory != "" && verifiedDirectory != dir {
				return invalid
			}
			verifiedDirectory = dir
		}
		status = combineResult(status, outcome)
	}
	return status
}

func combineResult(current, next result) result {
	switch {
	case current == verified || next == verified:
		return verified
	case current == invalid || next == invalid:
		return invalid
	case current == unavailable || next == unavailable:
		return unavailable
	case current == unconfigured || next == unconfigured:
		return unconfigured
	default:
		return unsigned
	}
}

func signatureDictionary(lines []string) (*httpsfv.Dictionary, error) {
	dictionary, err := httpsfv.UnmarshalDictionary(lines)
	if err != nil {
		return nil, err
	}
	// The SF parser uses last-member precedence. Reject duplicate labels in
	// signature proof fields so proxies cannot disagree about the claimed signer.
	count := len(lines)
	for _, line := range lines {
		var quoted, escaped bool
		for _, c := range line {
			switch {
			case escaped:
				escaped = false
			case quoted && c == '\\':
				escaped = true
			case c == '"':
				quoted = !quoted
			case c == ',' && !quoted:
				count++
			}
		}
	}
	if len(dictionary.Names()) != count {
		return nil, errors.New("ambiguous signature dictionary")
	}
	return dictionary, nil
}

func verifySignature(r *http.Request, now time.Time, label string, spec httpsfv.InnerList, signatures, directories *httpsfv.Dictionary, legacy bool, lookup keyLookup) (string, result) {
	directoryMember, _ := directories.Get(label)
	item, ok := directoryMember.(httpsfv.Item)
	if !ok || len(item.Params.Names()) != 0 {
		return "", invalid
	}
	directory, ok := item.Value.(string)
	if !ok || directory == "" {
		return "", invalid
	}
	signatureMember, _ := signatures.Get(label)
	signatureItem, ok := signatureMember.(httpsfv.Item)
	if !ok || len(signatureItem.Params.Names()) != 0 {
		return "", invalid
	}
	sig, ok := signatureItem.Value.([]byte)
	if !ok || len(sig) != ed25519.SignatureSize {
		return "", invalid
	}

	createdParam, _ := spec.Params.Get("created")
	expiresParam, _ := spec.Params.Get("expires")
	keyParam, _ := spec.Params.Get("keyid")
	created, hasCreated := createdParam.(int64)
	expires, hasExpires := expiresParam.(int64)
	keyID, hasKeyID := keyParam.(string)
	if legacy && len(keyID) == 44 && strings.HasSuffix(keyID, "=") {
		keyID = keyID[:43]
	}
	if !hasCreated || !hasExpires || !hasKeyID || len(keyID) != 43 || created > now.Unix()+30 ||
		expires <= now.Unix() || expires <= created || expires-created > 86400 {
		return "", invalid
	}
	if alg, present := spec.Params.Get("alg"); present && alg != "ed25519" {
		return "", invalid
	}
	key, outcome := lookup(directory, keyID, now)
	if outcome != verified {
		return "", outcome
	}
	base, err := signatureBase(r, label, spec, item, legacy)
	if err != nil || !ed25519.Verify(key, []byte(base), sig) {
		return "", invalid
	}
	return directory, verified
}

func signatureBase(r *http.Request, label string, spec httpsfv.InnerList, signer httpsfv.Item, legacy bool) (string, error) {
	if len(spec.Items) > 16 {
		return "", errors.New("too many signed components")
	}
	var text strings.Builder
	var authority, directory bool
	seen := make(map[string]bool, len(spec.Items))
	for _, component := range spec.Items {
		name, ok := component.Value.(string)
		if !ok || name == "" || name != strings.ToLower(name) {
			return "", errors.New("invalid component identifier")
		}
		key, err := httpsfv.Marshal(component)
		if err != nil || seen[key] {
			return "", errors.New("ambiguous component identifier")
		}
		seen[key] = true
		if name == "signature-agent" {
			signerKey, _ := component.Params.Get("key")
			directory = (legacy && len(component.Params.Names()) == 0) ||
				(!legacy && signerKey == label && len(component.Params.Names()) == 1)
			if !directory {
				return "", errors.New("wrong signer label")
			}
			value, _ := httpsfv.Marshal(signer)
			text.WriteString(key + ": " + value + "\n")
			continue
		}
		if len(component.Params.Names()) != 0 {
			return "", errors.New("unsupported component parameters")
		}
		value, err := componentValue(r, name)
		if err != nil {
			return "", err
		}
		authority = authority || name == "@authority" || name == "@target-uri"
		text.WriteString(key + ": " + value + "\n")
		if text.Len() > maxSignatureHeaders {
			return "", errors.New("signature base exceeds size limit")
		}
	}
	if !authority || !directory {
		return "", errors.New("signature lacks authority or directory binding")
	}
	params, err := httpsfv.Marshal(spec)
	if err != nil {
		return "", err
	}
	return text.String() + `"@signature-params": ` + params, nil
}

func componentValue(r *http.Request, name string) (string, error) {
	original, requestURI := r.URL, r.RequestURI
	if target, ok := r.Context().Value(receivedTargetKey{}).(receivedTarget); ok {
		original, requestURI = &target.url, target.requestURI
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	authority := normalizedAuthority(r.Host, scheme)
	path := original.EscapedPath()
	if path == "" {
		path = "/"
	}
	switch name {
	case "@authority":
		return authority, nil
	case "@method":
		return r.Method, nil
	case "@scheme":
		return scheme, nil
	case "@path":
		return path, nil
	case "@query":
		return "?" + original.RawQuery, nil
	case "@request-target":
		if requestURI != "" {
			return requestURI, nil
		}
		return path + querySuffix(original), nil
	case "@target-uri":
		return scheme + "://" + authority + path + querySuffix(original), nil
	case "content-length":
		if len(r.Header.Values(name)) == 0 && r.ContentLength > 0 {
			return strconv.FormatInt(r.ContentLength, 10), nil
		}
	}
	values := r.Header.Values(name)
	if strings.HasPrefix(name, "@") || len(values) == 0 {
		return "", errors.New("covered component is unavailable")
	}
	var value strings.Builder
	for i, field := range values {
		if value.Len()+len(field) > maxSignatureHeaders || strings.ContainsAny(field, "\r\n") {
			return "", errors.New("invalid covered header")
		}
		if i != 0 {
			value.WriteString(", ")
		}
		value.WriteString(strings.Trim(field, " \t"))
	}
	return value.String(), nil
}

func querySuffix(target *url.URL) string {
	if target.ForceQuery || target.RawQuery != "" {
		return "?" + target.RawQuery
	}
	return ""
}

func normalizedAuthority(host, scheme string) string {
	authority := strings.ToLower(host)
	if name, port, err := net.SplitHostPort(authority); err == nil &&
		(scheme == "https" && port == "443" || scheme == "http" && port == "80") {
		if strings.Contains(name, ":") {
			return "[" + name + "]"
		}
		return name
	}
	return authority
}
