package v1alpha1

// TopicObservation are the observable fields of a Topic.
type TopicObservation struct {
	ID string `json:"id,omitempty"`
	// ReplicationFactor is the observed number of replicas for the topic.
	ReplicationFactor int `json:"replicationFactor,omitempty"`
	// Partitions is the observed number of partitions for the topic.
	Partitions int `json:"partitions,omitempty"`
	// Config is the observed topic configuration from Kafka.
	// +optional
	Config map[string]*string `json:"config,omitempty"`
	// ManagedConfigKeys are the config keys the provider applied from the spec.
	// A key removed from the spec stays here until Kafka no longer overrides it.
	// +optional
	ManagedConfigKeys []string `json:"managedConfigKeys,omitempty"`
}

// TopicParameters are the configurable fields of a Topic.
type TopicParameters struct {
	// ReplicationFactor defines the number of replicas the topic should have.
	// +kubebuilder:validation:Minimum:=1
	ReplicationFactor int `json:"replicationFactor"`
	// Partitions defines the number of partitions the topic should have.
	// +kubebuilder:validation:Minimum:=1
	Partitions int `json:"partitions"`
	// Config is an optional map of string key/ value pairs.
	// Removing a key resets it to the broker default. Keys never set here are left alone.
	// Lowering retention.ms or retention.bytes, or removing them when the broker default is lower, deletes data.
	// +optional
	Config map[string]*string `json:"config,omitempty"`
}
