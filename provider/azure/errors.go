package azure

import (
	"errors"
	"net/http"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/azure/arm"
)

// Errors the provider finds itself.
var (
	errTarget = &provider.Error{Class: provider.Invalid, Code: "AZURE_TARGET_INCOMPLETE",
		Message: "the placement must give an Azure subscription, and a resource group or a location"}
	errOutside = &provider.Error{Class: provider.Invalid, Code: "AZURE_OUTSIDE_TARGET",
		Message: "this resource would be outside the subscription or resource group it belongs in"}
	errResource = &provider.Error{Class: provider.Invalid, Code: "AZURE_RESOURCE_INVALID",
		Message: "this intent type describes a resource in a way Azure doesn't have"}
	errReplace = &provider.Error{Class: provider.Invalid, Code: "REPLACE_NOT_SUPPORTED",
		Message: "this setting can only be chosen when the resource is made"}
	errAlreadyExists = &provider.Error{Class: provider.ActionRequired, Code: "RESOURCE_ALREADY_EXISTS",
		Message: "a resource like this already exists and Trellis didn't make it; rename yours, or remove the other one"}
	errNotOurs = &provider.Error{Class: provider.ActionRequired, Code: "RESOURCE_NOT_OURS",
		Message: "the resource no longer has the tag that says Trellis made it, so Trellis won't touch it"}
	errGroupInUse = &provider.Error{Class: provider.Transient, Code: "AZURE_GROUP_NOT_EMPTY",
		Message: "the resource group still has something in it; it is deleted once it is empty"}
	errVanished = &provider.Error{Class: provider.Transient, Code: "AZURE_RESOURCE_VANISHED",
		Message: "the resource was made, but Azure doesn't show it; trying again"}
	errLookup = &provider.Error{Class: provider.Invalid, Code: "LOOKUP_INVALID",
		Message: "this intent type looks something up in a way the Azure provider doesn't understand"}
	errNothingFound = &provider.Error{Class: provider.ActionRequired, Code: "AZURE_NOTHING_FOUND",
		Message: "something this needs doesn't exist in Azure yet"}
)

var (
	errCredentials = &provider.Error{Class: provider.ActionRequired, Code: "AZURE_CREDENTIALS",
		Message: "the Azure provider has no valid credentials"}
	errAccess = &provider.Error{Class: provider.ActionRequired, Code: "AZURE_ACCESS_DENIED",
		Message: "the Azure provider lacks a permission"}
	errThrottled = &provider.Error{Class: provider.Transient, Code: "AZURE_THROTTLED",
		Message: "Azure asked to slow down; trying again"}
	errProblem = &provider.Error{Class: provider.Transient, Code: "AZURE_PROBLEM",
		Message: "Azure had a problem; trying again"}
	errSetting = &provider.Error{Class: provider.Invalid, Code: "AZURE_INVALID_REQUEST",
		Message: "Azure refused a setting of this resource"}
	errOther = &provider.Error{Class: provider.ActionRequired, Code: "AZURE_ERROR",
		Message: "Azure refused the request"}
	errUnreachable = &provider.Error{Class: provider.Transient, Code: "AZURE_UNREACHABLE",
		Message: "Azure didn't answer; trying again", Unsettled: true}
)

// meanings says what ARM's error codes mean. One that isn't here is judged
// by its HTTP status.
var meanings = byCode(map[*provider.Error][]string{
	errCredentials:   {"InvalidAuthenticationToken", "InvalidAuthenticationTokenTenant", "ExpiredAuthenticationToken", "AuthenticationFailed"},
	errAccess:        {"AuthorizationFailed", "LinkedAuthorizationFailed"},
	errThrottled:     {"TooManyRequests", "SubscriptionRequestsThrottled"},
	errProblem:       {"InternalServerError", "ServiceUnavailable", "ServerTimeout", "GatewayTimeout", "RetryableError", "DeploymentCanceled"},
	errReplace:       {"PropertyChangeNotAllowed", "InvalidResourceLocation"},
	errAlreadyExists: {"StorageAccountAlreadyTaken", "StorageAccountAlreadyExists", "StorageAccountInAnotherResourceGroup", "VaultAlreadyExists", "DnsRecordInUse"},
	errSetting: {"BadRequest", "InvalidParameter", "InvalidRequestContent", "InvalidRequestFormat", "InvalidTemplate", "InvalidTemplateDeployment",
		"AccountNameInvalid", "LocationRequired", "LocationNotAvailableForResourceType", "ReservedResourceName"},
	{Class: provider.Transient, Code: "AZURE_BUSY",
		Message: "Azure is still busy with another change; trying again"}: {"AnotherOperationInProgress", "ResourceGroupBeingDeleted", "StorageAccountOperationInProgress"},
	{Class: provider.ActionRequired, Code: "AZURE_SUBSCRIPTION_NOT_FOUND",
		Message: "the Azure subscription doesn't exist, or the provider has no access to it"}: {"SubscriptionNotFound", "InvalidSubscriptionId"},
	{Class: provider.ActionRequired, Code: "AZURE_GROUP_NOT_FOUND",
		Message: "the resource group doesn't exist"}: {"ResourceGroupNotFound"},
	{Class: provider.ActionRequired, Code: "AZURE_NOT_REGISTERED",
		Message: "the subscription isn't registered for this kind of resource"}: {"MissingSubscriptionRegistration", "SubscriptionNotRegistered", "InvalidSubscriptionRegistrationState"},
	{Class: provider.ActionRequired, Code: "AZURE_POLICY",
		Message: "a policy of the Azure subscription doesn't allow this"}: {"RequestDisallowedByPolicy"},
	{Class: provider.ActionRequired, Code: "AZURE_LOCKED",
		Message: "a lock in Azure doesn't allow this"}: {"ScopeLocked"},
	{Class: provider.ActionRequired, Code: "AZURE_IN_USE",
		Message: "something else in Azure still uses this resource"}: {"InUseSubnetCannotBeDeleted", "CannotDeleteResource"},
	{Class: provider.ActionRequired, Code: "AZURE_QUOTA",
		Message: "a limit of the Azure subscription is reached"}: {"QuotaExceeded", "ResourceQuotaExceeded", "DeploymentQuotaExceeded", "PublicIPCountLimitReached", "SubnetIsFull"},
	{Class: provider.ActionRequired, Code: "AZURE_NO_CAPACITY",
		Message: "Azure can't offer this size in this location right now"}: {"AllocationFailed", "ZonalAllocationFailed", "SkuNotAvailable", "RegionDoesNotAllowProvisioning"},
	{Class: provider.Invalid, Code: "AZURE_TYPE_NOT_FOUND",
		Message: "Azure doesn't have this resource type, or not at this API version"}: {"InvalidResourceType", "InvalidResourceNamespace", "NoRegisteredProviderFound"},
})

func byCode(table map[*provider.Error][]string) map[string]*provider.Error {
	out := map[string]*provider.Error{}
	for meaning, codes := range table {
		for _, code := range codes {
			out[code] = meaning
		}
	}
	return out
}

// unsettled is an error that says nothing about a deployment an earlier call
// may have started.
type unsettled struct{ error }

func (u *unsettled) Unwrap() error { return u.error }

// classify decides what an error means for Trellis.
func classify(err error) *provider.Error {
	pe := *meaning(err)
	var open *unsettled
	var no *arm.Error
	if errors.As(err, &open) || errors.As(err, &no) && no.Status >= http.StatusInternalServerError {
		pe.Unsettled = true
	}
	return &pe
}

func meaning(err error) *provider.Error {
	var own *provider.Error
	var no *arm.Error
	switch {
	case errors.As(err, &own):
		return own
	case errors.Is(err, arm.ErrInvalid):
		return errResource
	case errors.Is(err, arm.ErrCredentials):
		return errCredentials
	case !errors.As(err, &no):
		return errUnreachable
	}
	for _, code := range no.Codes {
		if known, ok := meanings[code]; ok {
			return known
		}
	}
	switch s := no.Status; {
	case s == http.StatusBadRequest:
		return errSetting
	case s == http.StatusUnauthorized:
		return errCredentials
	case s == http.StatusForbidden:
		return errAccess
	case s == http.StatusTooManyRequests:
		return errThrottled
	case s >= http.StatusInternalServerError:
		return errProblem
	}
	return errOther
}
