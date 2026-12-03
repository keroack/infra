package outdated

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

// get reads an upstream's answer, at most 16 MB, with these request headers.
func get(client *Client, address string, headers map[string]string) (*http.Response, []byte, error) {
	request, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		return nil, nil, err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.HTTP.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	return response, body, err
}

// getJSON decodes an upstream's JSON answer into value.
func getJSON(client *Client, address string, value any) error {
	response, body, err := get(client, address, map[string]string{"Accept": "application/json"})
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", address, response.Status)
	}
	return json.Unmarshal(body, value)
}

// tagged is the version a tag spells as pattern does ({version} in it), or false.
func tagged(pattern, tag string) (string, bool) {
	before, after, _ := strings.Cut(pattern, "{version}")
	expression := regexp.MustCompile("^" + regexp.QuoteMeta(before) + "(.+)" + regexp.QuoteMeta(after) + "$")
	match := expression.FindStringSubmatch(tag)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// githubReleases is a repository's latest release.
type githubReleases struct{ feed catalog.Feed }

func (s githubReleases) Newest(client *Client) (string, error) {
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := getJSON(client, client.GitHub+"/repos/"+s.feed.Repository+"/releases/latest", &release); err != nil {
		return "", err
	}
	version, ok := tagged(s.feed.Tag, release.Tag)
	if !ok {
		return "", fmt.Errorf("%s's latest release %s is not %s", s.feed.Repository, release.Tag, s.feed.Tag)
	}
	return version, nil
}

// githubTags is a repository's newest tag, for one that publishes no releases.
type githubTags struct{ feed catalog.Feed }

func (s githubTags) Newest(client *Client) (string, error) {
	var tags []struct {
		Name string `json:"name"`
	}
	if err := getJSON(client, client.GitHub+"/repos/"+s.feed.Repository+"/tags?per_page=100", &tags); err != nil {
		return "", err
	}
	var versions []string
	for _, tag := range tags {
		if version, ok := tagged(s.feed.Tag, tag.Name); ok {
			versions = append(versions, version)
		}
	}
	return newest(versions, s.feed.Repository+"'s tags")
}

// properties is the value a key=value file at a URL gives the key version names.
type properties struct{ feed catalog.Feed }

func (s properties) Newest(client *Client) (string, error) {
	response, body, err := get(client, s.feed.URL, nil)
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", s.feed.URL, response.Status)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok && strings.TrimSpace(key) == s.feed.Version {
			return strings.TrimSpace(value), nil
		}
	}
	return "", fmt.Errorf("%s names no %s", s.feed.URL, s.feed.Version)
}

// jsonIndex is the newest version a JSON index lists among the items its where matches.
type jsonIndex struct{ feed catalog.Feed }

func (s jsonIndex) Newest(client *Client) (string, error) {
	var document any
	if err := getJSON(client, s.feed.URL, &document); err != nil {
		return "", err
	}
	items, ok := pointed(document, s.feed.Items)
	if !ok {
		return "", fmt.Errorf("%s has no %q", s.feed.URL, s.feed.Items)
	}
	listed, isList := items.([]any)
	if !isList {
		listed = []any{items}
	}
	var versions []string
	for _, item := range listed {
		if s.matches(item) {
			if version, ok := pointed(item, s.feed.Version); ok {
				if text, ok := version.(string); ok {
					versions = append(versions, strings.TrimPrefix(text, s.feed.Prefix))
				}
			}
		}
	}
	return newest(versions, s.feed.URL)
}

// matches reports whether an item has each value the feed's where names: "*" any true value.
func (s jsonIndex) matches(item any) bool {
	for pointer, want := range s.feed.Where {
		value, ok := pointed(item, pointer)
		if want == "*" {
			ok = ok && value != nil && value != false && value != ""
		} else {
			ok = ok && value == want
		}
		if !ok {
			return false
		}
	}
	return true
}

// pointed is the value a JSON pointer names in a decoded document.
func pointed(document any, pointer string) (any, bool) {
	if pointer == "" {
		return document, true
	}
	value := document
	for _, token := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		token = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
		switch container := value.(type) {
		case map[string]any:
			next, ok := container[token]
			if !ok {
				return nil, false
			}
			value = next
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(container) {
				return nil, false
			}
			value = container[index]
		default:
			return nil, false
		}
	}
	return value, true
}

// ociTag is the digest an OCI repository's tag names now: of the manifest for the feed's
// platform when the tag names an index, else of what the tag names.
type ociTag struct{ feed catalog.Feed }

const manifestTypes = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

func (s ociTag) Newest(client *Client) (string, error) {
	response, body, err := registryGet(client, s.feed.Repository, "/manifests/"+s.feed.Tag, manifestTypes)
	if err != nil {
		return "", err
	}
	digest := response.Header.Get("Docker-Content-Digest")
	if s.feed.Platform != "" {
		var index struct {
			Manifests []struct {
				Digest   string `json:"digest"`
				Platform struct {
					OS           string `json:"os"`
					Architecture string `json:"architecture"`
				} `json:"platform"`
			} `json:"manifests"`
		}
		if err := json.Unmarshal(body, &index); err != nil {
			return "", err
		}
		digest = ""
		for _, manifest := range index.Manifests {
			if manifest.Platform.OS+"/"+manifest.Platform.Architecture == s.feed.Platform {
				digest = manifest.Digest
			}
		}
	}
	hex, ok := strings.CutPrefix(digest, "sha256:")
	if !ok {
		return "", fmt.Errorf("%s:%s names no %s manifest", s.feed.Repository, s.feed.Tag, s.feed.Platform)
	}
	return hex, nil
}

// ociTags is the newest version an OCI repository's tags spell as the feed's tag does.
type ociTags struct{ feed catalog.Feed }

func (s ociTags) Newest(client *Client) (string, error) {
	var versions []string
	for page := "/tags/list?n=1000"; page != ""; {
		response, body, err := registryGet(client, s.feed.Repository, page, "application/json")
		if err != nil {
			return "", err
		}
		var listed struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal(body, &listed); err != nil {
			return "", err
		}
		for _, tag := range listed.Tags {
			if version, ok := tagged(s.feed.Tag, tag); ok {
				versions = append(versions, version)
			}
		}
		page = nextPage(response.Header.Get("Link"))
	}
	return newest(versions, s.feed.Repository+"'s tags")
}

// nextPage is the path after /v2/<name> a registry's Link header names as the next page.
func nextPage(link string) string {
	match := regexp.MustCompile(`<[^>]*?/v2/[^>]*?(/tags/list[^>]*)>;\s*rel="next"`).FindStringSubmatch(link)
	if match == nil {
		return ""
	}
	return match[1]
}

// registryGet reads what a registry answers at a path under a repository, taking the pull token
// its Bearer challenge points to when it asks for one.
func registryGet(client *Client, repository, path, accept string) (*http.Response, []byte, error) {
	host, name, _ := strings.Cut(repository, "/")
	address := "https://" + host + "/v2/" + name + path
	headers := map[string]string{"Accept": accept}
	response, body, err := get(client, address, headers)
	if err == nil && response.StatusCode == http.StatusUnauthorized {
		token, tokenErr := registryToken(client, response.Header.Get("WWW-Authenticate"))
		if tokenErr != nil {
			return nil, nil, tokenErr
		}
		headers["Authorization"] = "Bearer " + token
		response, body, err = get(client, address, headers)
	}
	if err != nil {
		return nil, nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("%s%s answered %s", repository, path, response.Status)
	}
	return response, body, nil
}

// registryToken is the pull token a registry's Bearer challenge points to.
func registryToken(client *Client, challenge string) (string, error) {
	fields := map[string]string{}
	for _, match := range regexp.MustCompile(`(\w+)="([^"]*)"`).FindAllStringSubmatch(challenge, -1) {
		fields[match[1]] = match[2]
	}
	if !strings.HasPrefix(challenge, "Bearer ") || fields["realm"] == "" {
		return "", fmt.Errorf("the registry asks for credentials: %s", challenge)
	}
	query := url.Values{}
	for _, name := range []string{"service", "scope"} {
		if fields[name] != "" {
			query.Set(name, fields[name])
		}
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := getJSON(client, fields["realm"]+"?"+query.Encode(), &answer); err != nil {
		return "", err
	}
	if answer.Token == "" {
		answer.Token = answer.AccessToken
	}
	return answer.Token, nil
}

// androidRepository is the newest stable package the Android repository has at the feed's path:
// the rest of its path when the feed's path ends with ";" or "-", else its revision.
type androidRepository struct{ feed catalog.Feed }

func (s androidRepository) Newest(client *Client) (string, error) {
	response, body, err := get(client, s.feed.URL, nil)
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", s.feed.URL, response.Status)
	}
	var repository struct {
		Packages []struct {
			Path    string `xml:"path,attr"`
			Channel struct {
				Ref string `xml:"ref,attr"`
			} `xml:"channelRef"`
			Revision struct {
				Major string `xml:"major"`
				Minor string `xml:"minor"`
				Micro string `xml:"micro"`
			} `xml:"revision"`
		} `xml:"remotePackage"`
	}
	if err := xml.Unmarshal(body, &repository); err != nil {
		return "", err
	}
	prefix := strings.HasSuffix(s.feed.Path, ";") || strings.HasSuffix(s.feed.Path, "-")
	var versions []string
	for _, pkg := range repository.Packages {
		if pkg.Channel.Ref != "channel-0" {
			continue
		}
		if rest, ok := strings.CutPrefix(pkg.Path, s.feed.Path); prefix && ok {
			versions = append(versions, rest)
		} else if !prefix && pkg.Path == s.feed.Path {
			parts := []string{pkg.Revision.Major, pkg.Revision.Minor, pkg.Revision.Micro}
			versions = append(versions, strings.TrimRight(strings.Join(parts, "."), "."))
		}
	}
	return newest(versions, s.feed.URL+" at "+s.feed.Path)
}
