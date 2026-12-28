package v1alpha1

// AccessControlListObservation are the observable fields of an AccessControlList.
type AccessControlListObservation struct {
	ID                        string `json:"id,omitempty"`
	ResourceName              string `json:"resourceName,omitempty"`
	ResourceType              string `json:"resourceType,omitempty"`
	ResourcePrincipal         string `json:"resourcePrincipal,omitempty"`
	ResourceHost              string `json:"resourceHost,omitempty"`
	ResourceOperation         string `json:"resourceOperation,omitempty"`
	ResourcePermissionType    string `json:"resourcePermissionType,omitempty"`
	ResourcePatternTypeFilter string `json:"resourcePatternTypeFilter,omitempty"`
}

// AccessControlListParameters are the configurable fields of a AccessControlList.
// Kafka cannot edit an ACL, so changing them creates a new ACL and then deletes the old one.
type AccessControlListParameters struct {
	// ResourceName is the name of the resource.
	ResourceName string `json:"resourceName"`
	// ResourceType is the type of resource.
	// Valid values are Topic, Group, Cluster, TransactionalID
	// +kubebuilder:validation:Enum=Topic;Group;Cluster;TransactionalID
	ResourceType string `json:"resourceType"`
	// ResourcePrincipal is the Principal that is being allowed or denied.
	ResourcePrincipal string `json:"resourcePrincipal"`
	// ResourceHost is the Host from which principal listed in ResourcePrinciple will have access.
	ResourceHost string `json:"resourceHost"`
	// ResourceOperation is the Operation that is being allowed or denied.
	// Valid values are All, Read, Write, Create, Delete, Alter, Describe, ClusterAction, DescribeConfigs, AlterConfigs, IdempotentWrite.
	// +kubebuilder:validation:Enum=All;Read;Write;Create;Delete;Alter;Describe;ClusterAction;DescribeConfigs;AlterConfigs;IdempotentWrite
	ResourceOperation string `json:"resourceOperation"`
	// ResourcePermissionType is the Type of permission.
	// Valid values are Allow, Deny.
	// +kubebuilder:validation:Enum=Allow;Deny
	ResourcePermissionType string `json:"resourcePermissionType"`
	// ResourcePatternTypeFilter is the pattern type of the resource name.
	// Valid values are Prefixed, Literal.
	// +kubebuilder:validation:Enum=Prefixed;Literal
	ResourcePatternTypeFilter string `json:"resourcePatternTypeFilter"`
}
