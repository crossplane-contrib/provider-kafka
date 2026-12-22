package topic

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/crossplane-contrib/provider-kafka/apis/v1alpha1"
)

// Topic is a holistic representation of a Kafka Topic with all configurable
// fields
type Topic struct {
	Name              string
	ReplicationFactor int16
	Partitions        int32
	ID                string
	Config            map[string]*string
	// Overrides are the keys in Config set on the topic itself, as opposed to inherited from the broker.
	Overrides []string
}

const (
	errCannotListTopics           = "cannot list topics"
	errNoCreateResponse           = "no create response for topic"
	errCannotDescribeTopic        = "cannot describe topics"
	errCannotFindTopicInDescribe  = "cannot find topic in describe result"
	errErrorInTopicDescribeResult = "error in topic describe result"
	errNoCreateResponseForTopic   = "no create response for topic"
	errCannotCreateTopic          = "cannot create topic"
	errNoDeleteResponseForTopic   = "no delete response for topic"
	errCannotDeleteTopic          = "cannot delete topic"
	errCannotGetTopic             = "cannot get topic"
	errCannotUpdateTopicConfigs   = "cannot update topic configs"
	errErrorInTopicMetadata       = "error in topic metadata"

	// ErrTopicDoesNotExist indicates that the topic of a given name doesn't exist in the external Kafka cluster
	ErrTopicDoesNotExist = "topic does not exist"
)

// ErrCannotDecreasePartitions indicates that reducing partition count is not supported by Kafka.
var ErrCannotDecreasePartitions = errors.New("cannot decrease topic partitions")

// topicReader is the subset of kadm.Client methods Get uses.
type topicReader interface {
	ListTopics(ctx context.Context, topics ...string) (kadm.TopicDetails, error)
	DescribeTopicConfigs(ctx context.Context, topics ...string) (kadm.ResourceConfigs, error)
}

// Get gets the topic from Kafka side and returns a Topic object.
func Get(ctx context.Context, client topicReader, name string) (*Topic, error) {
	td, err := client.ListTopics(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", errCannotListTopics, err)
	}
	t := td[name]
	// Kafka answers an invalid name with InvalidTopicException, and no topic can have one.
	if errors.Is(t.Err, kerr.UnknownTopicOrPartition) || errors.Is(t.Err, kerr.InvalidTopicException) {
		return nil, fmt.Errorf("%s: %w", ErrTopicDoesNotExist, t.Err)
	}
	if t.Err != nil {
		return nil, fmt.Errorf("%s: %w", errErrorInTopicMetadata, t.Err)
	}

	tc, err := client.DescribeTopicConfigs(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", errCannotDescribeTopic, err)
	}

	ts := Topic{}
	ts.Name = name
	ts.Partitions = int32(len(t.Partitions))
	if len(t.Partitions) > 0 {
		ts.ReplicationFactor = int16(len(t.Partitions[0].Replicas))
	}
	ts.ID = t.ID.String()

	rc, err := tc.On(name, nil)
	if err != nil {
		return nil, fmt.Errorf(errCannotFindTopicInDescribe+": %w", err)
	}
	if rc.Err != nil {
		return nil, fmt.Errorf(errErrorInTopicDescribeResult+": %w", rc.Err)
	}
	ts.setConfigs(rc.Configs)
	return &ts, nil
}

// setConfigs fills Config and Overrides from a describe result.
func (t *Topic) setConfigs(configs []kadm.Config) {
	t.Config = make(map[string]*string, len(configs))
	for _, c := range configs {
		t.Config[c.Key] = c.Value
		if c.Source == kmsg.ConfigSourceDynamicTopicConfig {
			t.Overrides = append(t.Overrides, c.Key)
		}
	}
}

// Create creates the topic from Kafka side. If the topic already exists, it
// returns nil (idempotent).
func Create(ctx context.Context, client *kadm.Client, topic *Topic) error {
	if _, err := Get(ctx, client, topic.Name); err == nil {
		return nil
	}

	resp, err := client.CreateTopics(ctx, topic.Partitions, topic.ReplicationFactor, topic.Config, topic.Name)
	if err != nil {
		return err
	}

	t, ok := resp[topic.Name]
	if !ok {
		return errors.New(errNoCreateResponseForTopic)
	}
	if t.Err != nil && !errors.Is(t.Err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("%s: %w", errCannotCreateTopic, t.Err)
	}

	return nil
}

// Delete deletes the topic from Kafka side
func Delete(ctx context.Context, client *kadm.Client, name string) error {
	td, err := client.DeleteTopics(ctx, name)
	if err != nil {
		return err
	}

	t, ok := td[name]
	if !ok {
		return errors.New(errNoDeleteResponseForTopic)
	}
	if t.Err != nil {
		return fmt.Errorf("%s: %w", errCannotDeleteTopic, t.Err)
	}

	return nil
}

// Update applies the partition count and the config of desired. It returns nil only when both are applied,
// because the caller then records the config keys as managed.
// Keys in managedKeys that desired no longer sets go back to the broker default.
func Update(ctx context.Context, client *kadm.Client, desired *Topic, managedKeys []string) error {
	existing, err := Get(ctx, client, desired.Name)
	if err != nil {
		return fmt.Errorf("%s: %w", errCannotGetTopic, err)
	}
	if existing == nil {
		return errors.New(ErrTopicDoesNotExist)
	}

	if desired.Partitions != existing.Partitions {
		if err := updatePartitions(ctx, client, desired, existing); err != nil {
			return err
		}
	}

	if desired.ReplicationFactor != existing.ReplicationFactor {
		return UpdateReplicationFactor(desired, existing)
	}

	return updateConfigs(ctx, client, desired, existing, managedKeys)
}

// updatePartitions updates a topic Partition count in Kafka, reusing the already-fetched existing topic.
func updatePartitions(ctx context.Context, client *kadm.Client, desired *Topic, existing *Topic) error {
	if desired.Partitions < existing.Partitions {
		return fmt.Errorf("%w from %d to %d: Kafka does not support reducing the number of partitions",
			ErrCannotDecreasePartitions, existing.Partitions, desired.Partitions)
	}
	resp, err := client.UpdatePartitions(ctx, int(desired.Partitions), desired.Name)
	if err != nil {
		return fmt.Errorf("cannot update topic partitions: %w", err)
	}
	r, err := resp.On(desired.Name, nil)
	if err != nil {
		return fmt.Errorf("cannot find topic in update partitions result: %w", err)
	}
	if r.Err != nil {
		return fmt.Errorf("error in update partitions result: %w", r.Err)
	}
	return nil
}

// UpdateReplicationFactor always fails: Kafka can only change the replication factor
// by reassigning every partition to an explicit list of brokers.
func UpdateReplicationFactor(desired *Topic, existing *Topic) error {
	return fmt.Errorf("cannot change replication factor from %d to %d: not supported, set the spec to match Kafka "+
		"(other changes to this topic are not applied until then)", existing.ReplicationFactor, desired.ReplicationFactor)
}

// updateConfigs updates topic config keys that differ, batching all changes into a single Kafka call.
func updateConfigs(ctx context.Context, client *kadm.Client, desired, existing *Topic, managedKeys []string) error {
	var changes []kadm.AlterConfig
	for key, value := range desired.Config {
		if stringValue(value) != stringValue(existing.Config[key]) {
			changes = append(changes, kadm.AlterConfig{
				Op:    kadm.SetConfig,
				Name:  key,
				Value: value,
			})
		}
	}
	for _, key := range RemovedConfigKeys(desired.Config, managedKeys, existing) {
		changes = append(changes, kadm.AlterConfig{Op: kadm.DeleteConfig, Name: key})
	}
	if len(changes) == 0 {
		return nil
	}
	r, err := client.AlterTopicConfigs(ctx, changes, desired.Name)
	if err != nil {
		return fmt.Errorf("%s: %w", errCannotUpdateTopicConfigs, err)
	}
	if len(r) > 0 && r[0].Err != nil {
		return fmt.Errorf("%s: %w", errCannotUpdateTopicConfigs, r[0].Err)
	}
	return nil
}

// RemovedConfigKeys returns the managedKeys that config no longer has and the observed topic still overrides.
func RemovedConfigKeys(config map[string]*string, managedKeys []string, observed *Topic) []string {
	var removed []string
	for _, key := range managedKeys {
		if _, ok := config[key]; !ok && slices.Contains(observed.Overrides, key) {
			removed = append(removed, key)
		}
	}
	return removed
}

// Generate is used to convert Crossplane TopicParameters to Kafka's Topic.
func Generate(name string, params *v1alpha1.TopicParameters) *Topic {
	tpc := &Topic{
		Name:              name,
		ReplicationFactor: int16(params.ReplicationFactor),
		Partitions:        int32(params.Partitions),
	}

	if len(params.Config) > 0 {
		tpc.Config = make(map[string]*string, len(params.Config))
		maps.Copy(tpc.Config, params.Config)
	}

	return tpc
}

// ToObservation converts a Kafka Topic to a TopicObservation.
func (t *Topic) ToObservation() v1alpha1.TopicObservation {
	return v1alpha1.TopicObservation{
		ID:                t.ID,
		ReplicationFactor: int(t.ReplicationFactor),
		Partitions:        int(t.Partitions),
		Config:            t.Config,
	}
}

// IsUpToDate returns true if the supplied Kubernetes resource matches the
// supplied Kafka Topic. Spec config keys not present in observed or with
// different values trigger an update. Broker defaults not in spec are ignored.
func IsUpToDate(in *v1alpha1.TopicParameters, observed *Topic) bool {
	if in.Partitions != int(observed.Partitions) {
		return false
	}
	if in.ReplicationFactor != int(observed.ReplicationFactor) {
		return false
	}
	for k, v := range in.Config {
		observedConfigValue, ok := observed.Config[k]
		if !ok || stringValue(v) != stringValue(observedConfigValue) {
			return false
		}
	}
	return true
}

func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
