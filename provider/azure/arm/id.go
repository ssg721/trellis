package arm

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalid means a type, name or place isn't one Azure could have.
var ErrInvalid = errors.New("not a valid Azure resource")

// Type is a resource type at one API version, written as Bicep writes it:
// Microsoft.Storage/storageAccounts@2023-05-01.
type Type struct {
	Namespace  string   // Microsoft.Storage
	Path       []string // storageAccounts, or virtualNetworks and subnets
	APIVersion string
}

var typeRE = regexp.MustCompile(`^([A-Za-z0-9]+(?:\.[A-Za-z0-9]+)+)((?:/[A-Za-z0-9_.-]+)+)@(\d{4}-\d{2}-\d{2}(?:-[a-z]+)?)$`)

// ParseType reads a type.
func ParseType(s string) (Type, error) {
	m := typeRE.FindStringSubmatch(s)
	if m == nil {
		return Type{}, fmt.Errorf("%w: type %q isn't like Microsoft.Storage/storageAccounts@2023-05-01", ErrInvalid, s)
	}
	return Type{Namespace: m[1], Path: strings.Split(m[2][1:], "/"), APIVersion: m[3]}, nil
}

// Name is the type without its API version.
func (t Type) Name() string { return t.Namespace + "/" + t.path() }

func (t Type) path() string { return strings.Join(t.Path, "/") }

// IsResourceGroup reports whether t is the resource group itself: the one
// type whose resources don't live under a provider.
func (t Type) IsResourceGroup() bool {
	return strings.EqualFold(t.Name(), "Microsoft.Resources/resourceGroups")
}

// ID is the id of the resource called name, in a place or on another
// resource. A child's name has its parents' names in it, as in an ARM
// template: network/subnet.
func (t Type) ID(in, name string) (string, error) {
	names := strings.Split(name, "/")
	if len(names) != len(t.Path) {
		return "", fmt.Errorf("%w: a %s needs %d names, got %q", ErrInvalid, t.Name(), len(t.Path), name)
	}
	if err := checkNames(names...); err != nil {
		return "", err
	}
	if t.IsResourceGroup() {
		return in + "/resourceGroups/" + name, nil
	}
	id := in + "/providers/" + t.Namespace
	for i, n := range names {
		id += "/" + t.Path[i] + "/" + n
	}
	return id, nil
}

// Scope is where resources are deployed: a resource group, or a whole
// subscription.
type Scope struct {
	Subscription  string
	ResourceGroup string // empty for the whole subscription
	Location      string // where Azure keeps a subscription's deployments
}

// Check reports what is missing or can't be a name.
func (s Scope) Check() error {
	if s.ResourceGroup == "" {
		return checkNames(s.Subscription, s.Location)
	}
	return checkNames(s.Subscription, s.ResourceGroup)
}

// ID is the id of the resource group or subscription.
func (s Scope) ID() string {
	id := "/subscriptions/" + s.Subscription
	if s.ResourceGroup != "" {
		id += "/resourceGroups/" + s.ResourceGroup
	}
	return id
}

// Contains reports whether the resource with this id is in s. Azure ignores
// the case of ids.
func (s Scope) Contains(id string) bool {
	if checkNames(strings.Split(strings.TrimPrefix(id, "/"), "/")...) != nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(id)+"/", strings.ToLower(s.ID())+"/")
}

// checkNames refuses what would change the meaning of the URL it goes in.
func checkNames(names ...string) error {
	for _, n := range names {
		if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\?#%`) {
			return fmt.Errorf("%w: %q can't be a name", ErrInvalid, n)
		}
	}
	return nil
}
