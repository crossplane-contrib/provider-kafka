package acl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/crossplane-contrib/provider-kafka/apis/v1alpha1"
	"github.com/crossplane-contrib/provider-kafka/internal/clients/kafka"
)

const errFilterOnly = "resourceType, resourceOperation and resourcePatternTypeFilter must name a single ACL: Any, Match and Unknown are not supported"

// adminClient is the subset of kadm.Client methods used by this package.
// *kadm.Client satisfies this interface without any changes to callers.
type adminClient interface {
	CreateACLs(ctx context.Context, b *kadm.ACLBuilder) (kadm.CreateACLsResults, error)
	DeleteACLs(ctx context.Context, b *kadm.ACLBuilder) (kadm.DeleteACLsResults, error)
	DescribeACLs(ctx context.Context, b *kadm.ACLBuilder) (kadm.DescribeACLsResults, error)
}

// AccessControlList is a holistic representation of a Kafka ACL with configurable
// fields
type AccessControlList struct {
	ResourceName              string `json:"ResourceName"`
	ResourceType              string `json:"ResourceType"`
	ResourcePrincipal         string `json:"ResourcePrincipal"`
	ResourceHost              string `json:"ResourceHost"`
	ResourceOperation         string `json:"ResourceOperation"`
	ResourcePermissionType    string `json:"ResourcePermissionType"`
	ResourcePatternTypeFilter string `json:"ResourcePatternTypeFilter"`
}

// filterOnly reports whether the ACL has values that Kafka accepts only to search for ACLs, never to create one.
// They can match several ACLs, so using them to delete would remove ACLs this resource does not own.
// The CRD rejects them, but resources stored before it did can still hold them.
func filterOnly(a *AccessControlList) bool {
	return a.ResourceType == kafka.ACLResourceTypeAny || a.ResourceType == kafka.ACLResourceTypeUnknown ||
		a.ResourceOperation == kafka.ACLOperationAny || a.ResourceOperation == kafka.ACLOperationUnknown ||
		a.ResourcePatternTypeFilter == kafka.ACLPatternTypeAny || a.ResourcePatternTypeFilter == kafka.ACLPatternTypeMatch
}

// buildACLBuilder constructs an ACLBuilder from an AccessControlList.
func buildACLBuilder(accessControlList *AccessControlList) (*kadm.ACLBuilder, error) {
	if filterOnly(accessControlList) {
		return nil, errors.New(errFilterOnly)
	}

	o, err := kmsg.ParseACLOperation(strings.ToLower(accessControlList.ResourceOperation))
	if err != nil {
		return nil, fmt.Errorf("did not return ACL Operation: %w", err)
	}

	rpt, err := kmsg.ParseACLResourcePatternType(strings.ToLower(accessControlList.ResourcePatternTypeFilter))
	if err != nil {
		return nil, fmt.Errorf("did not return parsing of ACL pattern: %w", err)
	}

	ab := kadm.NewACLs().Operations(o).ResourcePatternType(rpt)
	if accessControlList.ResourcePermissionType == kafka.ACLPermissionTypeDeny {
		ab = ab.Deny(accessControlList.ResourcePrincipal).DenyHosts(accessControlList.ResourceHost)
	} else {
		// Resources stored before the CRD rejected Any and Unknown can still hold them, and they created an Allow ACL.
		ab = ab.Allow(accessControlList.ResourcePrincipal).AllowHosts(accessControlList.ResourceHost)
	}

	switch accessControlList.ResourceType {
	case kafka.ACLResourceTypeTopic:
		ab = ab.Topics(accessControlList.ResourceName)
	case kafka.ACLResourceTypeGroup:
		ab = ab.Groups(accessControlList.ResourceName)
	case kafka.ACLResourceTypeTransactionalID:
		ab = ab.TransactionalIDs(accessControlList.ResourceName)
	case kafka.ACLResourceTypeCluster:
		ab = ab.Clusters()
	}

	return ab, nil
}

// List lists all the ACLs in Kafka
func List(ctx context.Context, cl adminClient, accessControlList *AccessControlList) (*AccessControlList, error) {
	// Kafka never creates such an ACL. Reporting it as missing lets the resource be deleted without touching Kafka.
	if filterOnly(accessControlList) {
		return nil, nil
	}

	ab, err := buildACLBuilder(accessControlList)
	if err != nil {
		return nil, err
	}

	resp, err := cl.DescribeACLs(ctx, ab)
	if err != nil {
		return nil, fmt.Errorf("describe ACLs failed: %w", err)
	}
	if len(resp) == 0 {
		return nil, nil
	}
	if resp[0].Err != nil {
		return nil, fmt.Errorf("describe ACLs failed: %w", resp[0].Err)
	}
	if len(resp[0].Described) == 0 {
		return nil, nil
	}

	acl := *accessControlList
	return &acl, nil
}

// Create creates an ACL from the Kafka side
func Create(ctx context.Context, cl adminClient, accessControlList *AccessControlList) error {
	ab, err := buildACLBuilder(accessControlList)
	if err != nil {
		return err
	}

	resp, err := cl.CreateACLs(ctx, ab)
	if err != nil {
		return err
	}
	if len(resp) == 0 {
		return errors.New("no create response for acl")
	}
	if resp[0].Err != nil {
		return fmt.Errorf("create ACL failed: %w", resp[0].Err)
	}
	if len(resp[0].Principal) == 0 {
		return errors.New("no create response for acl")
	}

	return nil
}

// Delete deletes an ACL from the Kafka side
func Delete(ctx context.Context, cl adminClient, accessControlList *AccessControlList) error {
	ab, err := buildACLBuilder(accessControlList)
	if err != nil {
		return err
	}

	resp, err := cl.DeleteACLs(ctx, ab)
	if err != nil {
		return err
	}
	for _, r := range resp {
		if r.Err != nil {
			return fmt.Errorf("delete ACL failed: %w", r.Err)
		}
	}
	return nil
}

// ConvertToJSON performs a json marshalling for ACLs
func ConvertToJSON(acl *AccessControlList) (string, error) {
	j, err := json.Marshal(acl)
	if err != nil {
		return "", fmt.Errorf("could not marshal ACL to JSON: %w", err)
	}

	return string(j), nil
}

// ConvertFromJSON performs a json unmarshalling for ACLs
func ConvertFromJSON(extname string) (*AccessControlList, error) {
	acl := AccessControlList{}
	err := json.Unmarshal([]byte(extname), &acl)
	if err != nil {
		return nil, fmt.Errorf("could not unmarshal ACL from JSON: %w", err)
	}
	return &acl, nil
}

// Diff performs a Diff of and existing and observed ACL and provides
// the User with an error string and the difference if one is found
func Diff(existing AccessControlList, observed AccessControlList) []string {
	diff := make([]string, 0)
	if existing.ResourceType != observed.ResourceType {
		str := "Resource Type has been updated, which is not allowed."
		diff = append(diff, str)
	}
	if existing.ResourcePrincipal != observed.ResourcePrincipal {
		str := "Resource Principal has been updated, which is not allowed."
		diff = append(diff, str)
	}
	if existing.ResourceHost != observed.ResourceHost {
		str := "Resource Host has been updated, which is not allowed."
		diff = append(diff, str)
	}
	if existing.ResourceOperation != observed.ResourceOperation {
		str := "Resource Operation has been updated, which is not allowed."
		diff = append(diff, str)
	}
	if existing.ResourcePermissionType != observed.ResourcePermissionType {
		str := "Resource Permission Type has been updated, which is not allowed."
		diff = append(diff, str)
	}
	if existing.ResourcePatternTypeFilter != observed.ResourcePatternTypeFilter {
		str := "Resource Pattern Type Filter has been updated, which is not allowed."
		diff = append(diff, str)
	}
	return diff
}

// CompareAcls performs an observed to incoming ACL comparison
func CompareAcls(extname AccessControlList, observed AccessControlList) bool {
	return extname == observed
}

// Generate is used to convert Crossplane AccessControlListParameters to Kafka's AccessControlList.
func Generate(params *v1alpha1.AccessControlListParameters) *AccessControlList {
	acl := &AccessControlList{
		ResourceName:              params.ResourceName,
		ResourceType:              params.ResourceType,
		ResourcePrincipal:         params.ResourcePrincipal,
		ResourceHost:              params.ResourceHost,
		ResourceOperation:         params.ResourceOperation,
		ResourcePermissionType:    params.ResourcePermissionType,
		ResourcePatternTypeFilter: params.ResourcePatternTypeFilter,
	}

	return acl
}

// IsUpToDate returns true if the supplied Kubernetes resource differs from the
// supplied Kafka ACLs.
func IsUpToDate(in *v1alpha1.AccessControlListParameters, observed *AccessControlList) bool {
	if in.ResourceType != observed.ResourceType {
		return false
	}
	if in.ResourcePrincipal != observed.ResourcePrincipal {
		return false
	}
	if in.ResourceHost != observed.ResourceHost {
		return false
	}
	if in.ResourceOperation != observed.ResourceOperation {
		return false
	}
	if in.ResourcePermissionType != observed.ResourcePermissionType {
		return false
	}
	if in.ResourcePatternTypeFilter != observed.ResourcePatternTypeFilter {
		return false
	}
	return true
}
