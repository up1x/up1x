package object

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	maxLabel     = 63
	maxSubdomain = 253
)

var (
	labelPattern   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	versionPattern = regexp.MustCompile(`^v[1-9][0-9]*((alpha|beta)[1-9][0-9]*)?$`)
	kindPattern    = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
)

// CheckName returns an error unless name is a DNS-1123 label: at most 63
// lowercase letters, digits and dashes, starting and ending with a letter or
// digit. Object names other than those of Definitions are labels.
func CheckName(name string) error {
	if len(name) > maxLabel {
		return fmt.Errorf("name %q is longer than %d characters", name, maxLabel)
	}
	if !labelPattern.MatchString(name) {
		return fmt.Errorf("name %q must be lowercase letters, digits and dashes, starting and ending with a letter or digit", name)
	}
	return nil
}

// CheckSubdomain returns an error unless name is a DNS-1123 subdomain: DNS-1123
// labels joined by dots, at most 253 characters in all. Definition names and
// API groups are subdomains.
func CheckSubdomain(name string) error {
	if len(name) > maxSubdomain {
		return fmt.Errorf("name %q is longer than %d characters", name, maxSubdomain)
	}
	for label := range strings.SplitSeq(name, ".") {
		if err := CheckName(label); err != nil {
			return fmt.Errorf("name %q is not a dot-separated list of DNS-1123 labels: %w", name, err)
		}
	}
	return nil
}

// ParseAPIVersion splits an apiVersion into its group and version. The
// group must be a non-empty DNS-1123 subdomain and the version v<N>,
// v<N>alpha<M> or v<N>beta<M> with N and M from 1.
func ParseAPIVersion(apiVersion string) (group, version string, err error) {
	group, version, ok := strings.Cut(apiVersion, "/")
	if !ok || group == "" {
		return "", "", fmt.Errorf("apiVersion %q must be <group>/<version>", apiVersion)
	}
	if err := CheckSubdomain(group); err != nil {
		return "", "", fmt.Errorf("apiVersion %q: group: %w", apiVersion, err)
	}
	if !versionPattern.MatchString(version) {
		return "", "", fmt.Errorf("apiVersion %q: version must be v<N>, v<N>alpha<M> or v<N>beta<M>", apiVersion)
	}
	return group, version, nil
}

// CheckKind returns an error unless kind is PascalCase: an uppercase ASCII
// letter followed by ASCII letters and digits.
func CheckKind(kind string) error {
	if !kindPattern.MatchString(kind) {
		return fmt.Errorf("kind %q must start with an uppercase letter and contain only letters and digits", kind)
	}
	return nil
}

// CheckNamespace returns an error unless ns is empty or DefaultNamespace.
func CheckNamespace(ns string) error {
	if ns != "" && ns != DefaultNamespace {
		return fmt.Errorf("namespace %q is not supported; only %q exists", ns, DefaultNamespace)
	}
	return nil
}
