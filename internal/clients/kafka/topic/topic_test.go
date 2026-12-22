package topic

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"

	clustertopic "github.com/crossplane-contrib/provider-kafka/apis/cluster/topic/v1alpha1"
	"github.com/crossplane-contrib/provider-kafka/apis/v1alpha1"
	"github.com/crossplane-contrib/provider-kafka/internal/clients/kafka"
)

const configKeyRetentionMs = "retention.ms"

var dataTesting = []byte(os.Getenv("KAFKA_CONFIG"))

func TestCreate(t *testing.T) {
	newAc, _ := kafka.NewAdminClient(context.Background(), dataTesting, nil)

	type args struct {
		ctx    context.Context
		client *kadm.Client
		topic  *Topic
	}
	{
		cases := map[string]struct {
			name    string
			args    args
			wantErr bool
		}{
			"CreateTopicOne": {
				name: "CreateTopicOne",
				args: args{
					ctx:    context.Background(),
					client: newAc,
					topic: &Topic{
						Name:              kafka.TestTopicName1,
						ReplicationFactor: 1,
						Partitions:        1,
						Config:            nil,
					},
				},
				wantErr: false,
			},

			"CreateTopicTwo": {
				name: "CreateTopicTwo",
				args: args{
					ctx:    context.Background(),
					client: newAc,
					topic: &Topic{
						Name:              "testTopic-2",
						ReplicationFactor: 1,
						Partitions:        1,
						Config:            nil,
					},
				},
				wantErr: false,
			},

			"CreateTopicThree": {
				name: "CreateTopicThree",
				args: args{
					ctx:    context.Background(),
					client: newAc,
					topic: &Topic{
						Name:              "testTopic-3",
						ReplicationFactor: 1,
						Partitions:        1,
						Config:            nil,
					},
				},
				wantErr: false,
			},
		}

		// TODO: Add test cases.

		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				if err := Create(tt.args.ctx, tt.args.client, tt.args.topic); (err != nil) != tt.wantErr {
					t.Errorf("Create() error = %v, wantErr %v", err, tt.wantErr)
				}
				// The controller acknowledges a create before the broker serves the topic's metadata,
				// so wait for it here: the tests below read these topics straight away.
				require.Eventually(t, func() bool {
					_, err := Get(tt.args.ctx, tt.args.client, tt.args.topic.Name)
					return err == nil
				}, 10*time.Second, 50*time.Millisecond, "topic %s never became visible", tt.args.topic.Name)
			})
		}
	}
}

func TestGet(t *testing.T) {
	newAc, _ := kafka.NewAdminClient(context.Background(), dataTesting, nil)

	type args struct {
		ctx    context.Context
		client *kadm.Client
		name   string
	}
	cases := map[string]struct {
		name    string
		args    args
		want    *Topic
		wantErr bool
	}{
		"GetTopicWorked": {
			name: "GetTopicWorked",
			args: args{
				ctx:    context.Background(),
				client: newAc,
				name:   kafka.TestTopicName1,
			},
			want: &Topic{
				Name:              kafka.TestTopicName1,
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            nil,
			},
			wantErr: false,
		},
		"GetTopicDoesNotExist": {
			name: "GetTopicDoesNotExist",
			args: args{
				ctx:    context.Background(),
				client: newAc,
				name:   "testTopic-00",
			},
			want: &Topic{
				Name:              kafka.TestTopicName1,
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            nil,
			},
			wantErr: true,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Get(tt.args.ctx, tt.args.client, tt.args.name)
			fmt.Println(err)
			if (err != nil) != tt.wantErr {
				t.Errorf("Get() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err == nil && got != nil {
				if got.Name != tt.args.name {
					t.Errorf("Get() Name = %v, want %v", got.Name, tt.args.name)
				}
				if got.Partitions != tt.want.Partitions {
					t.Errorf("Get() Partitions = %v, want %v", got.Partitions, tt.want.Partitions)
				}
				if got.ReplicationFactor != tt.want.ReplicationFactor {
					t.Errorf("Get() ReplicationFactor = %v, want %v", got.ReplicationFactor, tt.want.ReplicationFactor)
				}
				if got.ID == "" {
					t.Errorf("Get() ID should not be empty")
				}
				if got.Config == nil {
					t.Errorf("Get() Config should not be nil")
				}
			}
		})
	}
}

// TestGetAtProviderFields verifies that Get() returns all fields needed for
// status.atProvider population, including topic config entries.
// Uses the Strimzi-managed "pre-existing" topic (cluster/local/kafka-cluster.yaml).
// fakeTopicReader returns err as the metadata error of every topic.
type fakeTopicReader struct{ err error }

func (f fakeTopicReader) ListTopics(_ context.Context, topics ...string) (kadm.TopicDetails, error) {
	td := kadm.TopicDetails{}
	for _, name := range topics {
		td[name] = kadm.TopicDetail{Topic: name, Err: f.err}
	}
	return td, nil
}

func (fakeTopicReader) DescribeTopicConfigs(context.Context, ...string) (kadm.ResourceConfigs, error) {
	return nil, nil
}

// TestGetMetadataErrors checks that only errors proving the topic is absent report it as missing.
// Observe removes the finalizer of a deleted Topic on that error, which would orphan a topic that still exists.
func TestGetMetadataErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err     error
		missing bool
	}{
		"UnknownTopic":        {err: kerr.UnknownTopicOrPartition, missing: true},
		"InvalidName":         {err: kerr.InvalidTopicException, missing: true},
		"AuthorizationFailed": {err: kerr.TopicAuthorizationFailed},
		"LeaderNotAvailable":  {err: kerr.LeaderNotAvailable},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := Get(context.Background(), fakeTopicReader{err: tc.err}, "orders")
			assert.Nil(t, got)
			require.ErrorIs(t, err, tc.err)
			assert.Equal(t, tc.missing, strings.HasPrefix(err.Error(), ErrTopicDoesNotExist))
		})
	}
}

func TestGetAtProviderFields(t *testing.T) {
	if len(dataTesting) == 0 {
		t.Skip("KAFKA_CONFIG not set, skipping integration test")
	}

	ctx := context.Background()
	newAc, err := kafka.NewAdminClient(ctx, dataTesting, nil)
	if err != nil {
		t.Fatalf("failed to create admin client: %v", err)
	}

	got, err := Get(ctx, newAc, "pre-existing")
	if err != nil {
		t.Fatalf("Get() returned error: %v", err)
	}

	if got.Name != "pre-existing" {
		t.Errorf("Name = %q, want %q", got.Name, "pre-existing")
	}
	if got.ID == "" {
		t.Error("ID should not be empty for an existing topic")
	}
	if got.Partitions != 1 {
		t.Errorf("Partitions = %d, want 1", got.Partitions)
	}
	if got.ReplicationFactor != 1 {
		t.Errorf("ReplicationFactor = %d, want 1", got.ReplicationFactor)
	}
	if got.Config == nil {
		t.Fatal("Config should not be nil")
	}
	if _, ok := got.Config[configKeyRetentionMs]; !ok {
		t.Error("Config should contain 'retention.ms' key")
	}
}

func TestGenerate(t *testing.T) {
	type args struct {
		name   string
		params *v1alpha1.TopicParameters
	}

	type want struct {
		topic *Topic
	}

	cases := map[string]struct {
		args args
		want want
	}{
		"ValidComparison": {
			args: args{
				name: "validComparison",
				params: &v1alpha1.TopicParameters{
					ReplicationFactor: 1,
					Partitions:        1,
					Config:            nil,
				},
			},
			want: want{
				&Topic{
					Name:              "validComparison",
					ReplicationFactor: 1,
					Partitions:        1,
					Config:            nil,
				},
			},
		},
	}

	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			topic := Generate(tt.args.name, tt.args.params)
			fmt.Println(topic)
			if diff := cmp.Diff(tt.want.topic, topic); diff != "" {
				t.Errorf("Generate() =  -want, +got:\n%s", diff)
			}
		})
	}
}

func TestIsUpToDate(t *testing.T) {
	t.Parallel()

	retentionMs := "86400000"
	retentionMsDiff := "172800000"
	segmentBytes := "1073741824"
	cleanupPolicy := "delete"

	cases := map[string]struct {
		in       *v1alpha1.TopicParameters
		observed *Topic
		want     bool
	}{
		"BothNilConfigs": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            nil,
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            nil,
			},
			want: true,
		},
		"DiffReplicationFactor": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 2,
				Partitions:        1,
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
			},
			want: false,
		},
		"DiffPartitions": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        3,
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
			},
			want: false,
		},
		"MatchingConfigs": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMs},
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMs},
			},
			want: true,
		},
		"DiffConfigValue": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMs},
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMsDiff},
			},
			want: false,
		},
		"SpecHasUnknownKey_NotUpToDate": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config: map[string]*string{
					configKeyRetentionMs: &retentionMs,
					"segment.bytes":      &segmentBytes, // broker doesn't return this
				},
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMs},
			},
			want: false,
		},
		"ObservedHasExtraKeys_ServerDefaults": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMs},
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config: map[string]*string{
					configKeyRetentionMs: &retentionMs,
					"cleanup.policy":     &cleanupPolicy,
				},
			},
			want: true,
		},
		"SpecExtraKeys_ButIntersectionDiffers": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config: map[string]*string{
					configKeyRetentionMs: &retentionMs,
					"segment.bytes":      &segmentBytes,
				},
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMsDiff},
			},
			want: false,
		},
		"EmptySpecConfig_ObservedHasConfigs": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{},
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMs},
			},
			want: true,
		},
		"NilSpecConfig_ObservedHasConfigs": {
			in: &v1alpha1.TopicParameters{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            nil,
			},
			observed: &Topic{
				ReplicationFactor: 1,
				Partitions:        1,
				Config:            map[string]*string{configKeyRetentionMs: &retentionMs},
			},
			want: true,
		},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := IsUpToDate(tt.in, tt.observed)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("IsUpToDate() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCreateDuplicateTopic(t *testing.T) {
	newAc, _ := kafka.NewAdminClient(context.Background(), dataTesting, nil)

	fmt.Printf("------Checking duplicate topic creation logic------")

	type args struct {
		ctx    context.Context
		client *kadm.Client
		topic  *Topic
	}
	{
		cases := map[string]struct {
			name    string
			args    args
			wantErr bool
		}{
			"CreateTopicOneExists_Idempotent": {
				name: "CreateTopicOneExists_Idempotent",
				args: args{
					ctx:    context.Background(),
					client: newAc,
					topic: &Topic{
						Name:              kafka.TestTopicName1,
						ReplicationFactor: 1,
						Partitions:        1,
						Config:            nil,
					},
				},
				wantErr: false,
			},

			"CreateTopicTwoExists_Idempotent": {
				name: "CreateTopicTwoExists_Idempotent",
				args: args{
					ctx:    context.Background(),
					client: newAc,
					topic: &Topic{
						Name:              "testTopic-2",
						ReplicationFactor: 1,
						Partitions:        1,
						Config:            nil,
					},
				},
				wantErr: false,
			},

			"CreateTopicThreeExists_Idempotent": {
				name: "CreateTopicThreeExists_Idempotent",
				args: args{
					ctx:    context.Background(),
					client: newAc,
					topic: &Topic{
						Name:              "testTopic-3",
						ReplicationFactor: 1,
						Partitions:        1,
						Config:            nil,
					},
				},
				wantErr: false,
			},
			"CreateTopicDoesNotExist": {
				name: "CreateTopicDoesNotExist",
				args: args{
					ctx:    context.Background(),
					client: newAc,
					topic: &Topic{
						Name:              "createTopic-doesNot-exist",
						ReplicationFactor: 1,
						Partitions:        1,
						Config:            nil,
					},
				},
				wantErr: false,
			},
		}

		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				if err := Create(tt.args.ctx, tt.args.client, tt.args.topic); (err != nil) != tt.wantErr {
					t.Errorf("Create() error = %v, wantErr %v", err, tt.wantErr)
				}
			})
		}
	}
}

func TestDelete(t *testing.T) {
	newAc, _ := kafka.NewAdminClient(context.Background(), dataTesting, nil)

	type args struct {
		ctx    context.Context
		client *kadm.Client
		name   string
	}
	cases := map[string]struct {
		name    string
		args    args
		wantErr bool
	}{
		"DeleteTopicOne": {
			name: "DeleteTopicOne",
			args: args{
				ctx:    context.Background(),
				client: newAc,
				name:   kafka.TestTopicName1,
			},
			wantErr: false,
		},
		"DeleteTopicTwo": {
			name: "DeleteTopicTwo",
			args: args{
				ctx:    context.Background(),
				client: newAc,
				name:   "testTopic-2",
			},
			wantErr: false,
		},
		"DeleteTopicThree": {
			name: "DeleteTopicThree",
			args: args{
				ctx:    context.Background(),
				client: newAc,
				name:   "testTopic-3",
			},
			wantErr: false,
		},
		"DeleteTopicThreeDoesNotExist": {
			name: "DeleteTopicThreeDoesNotExist",
			args: args{
				ctx:    context.Background(),
				client: newAc,
				name:   "create3",
			},
			wantErr: true,
		},
		"DeleteTopicThatDoesNotExist": {
			name: "DeleteTopicThatDoesNotExist",
			args: args{
				ctx:    context.Background(),
				client: newAc,
				name:   "createTopic-doesNot-exist",
			},
			wantErr: false,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if err := Delete(tt.args.ctx, tt.args.client, tt.args.name); (err != nil) != tt.wantErr {
				t.Errorf("Delete() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestPreExistingTopicReconcile verifies that Get() on a Strimzi-created topic
// returns all fields needed to populate status.atProvider when imported via
// crossplane.io/external-name annotation.
func TestPreExistingTopicReconcile(t *testing.T) {
	if len(dataTesting) == 0 {
		t.Skip("KAFKA_CONFIG not set, skipping integration test")
	}

	ctx := context.Background()
	client, err := kafka.NewAdminClient(ctx, dataTesting, nil)
	require.NoError(t, err, "failed to create admin client")

	// "pre-existing" topic is created by Strimzi (cluster/local/kafka-cluster.yaml).
	cr := &clustertopic.Topic{
		Name: "my-cr-name",
	}
	meta.SetExternalName(cr, "pre-existing")

	// Create on an already-existing topic must succeed (idempotent)
	err = Create(ctx, client, &Topic{
		Name:              meta.GetExternalName(cr),
		ReplicationFactor: 1,
		Partitions:        1,
	})
	require.NoError(t, err, "Create on pre-existing topic should be idempotent")

	// Get must return all fields needed for status.atProvider
	got, err := Get(ctx, client, meta.GetExternalName(cr))
	require.NoError(t, err, "Get on pre-existing topic should succeed")

	// Populate status.atProvider the same way the controller does.
	cr.Status.AtProvider = v1alpha1.TopicObservation{
		ID:                got.ID,
		ReplicationFactor: int(got.ReplicationFactor),
		Partitions:        int(got.Partitions),
		Config:            got.Config,
	}

	assert.NotEmpty(t, cr.Status.AtProvider.ID, "status.atProvider.id")
	assert.Equal(t, 1, cr.Status.AtProvider.ReplicationFactor, "status.atProvider.replicationFactor")
	assert.Equal(t, 1, cr.Status.AtProvider.Partitions, "status.atProvider.partitions")
	assert.NotEmpty(t, cr.Status.AtProvider.Config, "status.atProvider.config must contain broker defaults")
}

// TestUpdateConfig creates its own topic, updates a config key, and verifies
// that a subsequent Get reflects the change. Uses a dedicated topic to avoid
// races with the Strimzi topic operator on the managed "pre-existing" topic.
func TestUpdateConfig(t *testing.T) {
	if len(dataTesting) == 0 {
		t.Skip("KAFKA_CONFIG not set, skipping integration test")
	}

	ctx := context.Background()
	client, err := kafka.NewAdminClient(ctx, dataTesting, nil)
	require.NoError(t, err, "failed to create admin client")

	const topicName = "test-update-config"

	err = Create(ctx, client, &Topic{
		Name:              topicName,
		Partitions:        1,
		ReplicationFactor: 1,
	})
	require.NoError(t, err, "failed to create test topic")
	t.Cleanup(func() { _ = Delete(ctx, client, topicName) })

	// KRaft metadata propagation can delay topic visibility after creation.
	var original *Topic
	require.Eventually(t, func() bool {
		original, err = Get(ctx, client, topicName)
		return err == nil
	}, 10*time.Second, 200*time.Millisecond, "topic not visible after creation")

	newRetention := "172800000"
	err = Update(ctx, client, &Topic{
		Name:              topicName,
		ReplicationFactor: original.ReplicationFactor,
		Partitions:        original.Partitions,
		Config:            map[string]*string{configKeyRetentionMs: &newRetention},
	}, nil)
	require.NoError(t, err, "Update config should succeed")

	// Brokers apply config changes from the KRaft metadata log asynchronously,
	// so a DescribeConfigs right after the update can still return the old value.
	var got *Topic
	require.Eventually(t, func() bool {
		got, err = Get(ctx, client, topicName)
		return err == nil && got.Config[configKeyRetentionMs] != nil &&
			*got.Config[configKeyRetentionMs] == newRetention
	}, 10*time.Second, 200*time.Millisecond, "updated retention.ms not visible")

	assert.Equal(t, topicName, got.Name)
	assert.NotEmpty(t, got.ID, "ID must be populated")
	assert.Equal(t, original.Partitions, got.Partitions)
	assert.Equal(t, original.ReplicationFactor, got.ReplicationFactor)
	require.NotNil(t, got.Config)
	assert.Equal(t, newRetention, *got.Config[configKeyRetentionMs],
		"status.atProvider.config should reflect the updated retention.ms")
}

// TestUpdateResetsRemovedConfigKeys checks that a managed key missing from the spec goes back to the
// broker default, even when the partition count changes in the same update,
// and that an override the spec never set is left alone.
func TestUpdateResetsRemovedConfigKeys(t *testing.T) {
	if len(dataTesting) == 0 {
		t.Skip("KAFKA_CONFIG not set, skipping integration test")
	}

	ctx := context.Background()
	client, err := kafka.NewAdminClient(ctx, dataTesting, nil)
	require.NoError(t, err, "failed to create admin client")

	const (
		topicName  = "test-reset-removed-config"
		foreignKey = "max.message.bytes"
	)
	retention, maxBytes := "172800000", "2000000"
	require.NoError(t, Create(ctx, client, &Topic{
		Name:              topicName,
		Partitions:        1,
		ReplicationFactor: 1,
		Config:            map[string]*string{configKeyRetentionMs: &retention, foreignKey: &maxBytes},
	}))
	t.Cleanup(func() { _ = Delete(ctx, client, topicName) })

	overrides := func(want ...string) func() bool {
		return func() bool {
			got, err := Get(ctx, client, topicName)
			return err == nil && assert.ObjectsAreEqual(want, slices.Sorted(slices.Values(got.Overrides)))
		}
	}
	require.Eventually(t, overrides(foreignKey, configKeyRetentionMs), 10*time.Second, 200*time.Millisecond)

	desired := &Topic{Name: topicName, Partitions: 2, ReplicationFactor: 1}
	require.NoError(t, Update(ctx, client, desired, []string{configKeyRetentionMs}))
	require.Eventually(t, overrides(foreignKey), 10*time.Second, 200*time.Millisecond, "retention.ms not reset")
	require.Eventually(t, func() bool {
		got, err := Get(ctx, client, topicName)
		return err == nil && got.Partitions == desired.Partitions
	}, 10*time.Second, 200*time.Millisecond, "partitions not updated")
}

func TestRemovedConfigKeys(t *testing.T) {
	t.Parallel()

	value := "1"
	observed := &Topic{Overrides: []string{"a", "b", "foreign"}}
	config := map[string]*string{"c": &value, "a": &value}

	assert.Equal(t, []string{"b"}, RemovedConfigKeys(config, []string{"a", "b", "reset"}, observed))
	assert.Empty(t, RemovedConfigKeys(nil, nil, observed), "overrides the spec never set are not managed")
}

// TestCreate_AlreadyExistsRace verifies that Create succeeds when another
// controller creates the topic between Get and CreateTopics (race condition).
// The raw kadm.CreateTopics call simulates that external creation.
func TestCreate_AlreadyExistsRace(t *testing.T) {
	if len(dataTesting) == 0 {
		t.Skip("KAFKA_CONFIG not set, skipping integration test")
	}

	ctx := context.Background()
	client, err := kafka.NewAdminClient(ctx, dataTesting, nil)
	require.NoError(t, err, "failed to create admin client")

	const topicName = "test-create-race-already-exists"

	// Create topic directly via kadm to simulate another controller.
	_, err = client.CreateTopics(ctx, 1, 1, nil, topicName)
	require.NoError(t, err, "raw CreateTopics should succeed")
	t.Cleanup(func() { _ = Delete(ctx, client, topicName) })

	// Create must succeed, either Get catches it (early return)
	// or CreateTopics returns TopicAlreadyExists.
	err = Create(ctx, client, &Topic{
		Name:              topicName,
		ReplicationFactor: 1,
		Partitions:        1,
	})
	require.NoError(t, err, "Create must be idempotent when topic already exists")
}

func TestUpdatePartitions_DecreasePartitionsFails(t *testing.T) {
	t.Parallel()

	err := updatePartitions(context.Background(), nil, &Topic{Partitions: 3}, &Topic{Partitions: 5})
	require.Error(t, err)
	require.ErrorIs(t, err, ErrCannotDecreasePartitions)
	assert.Contains(t, err.Error(), "from 5 to 3")
}

func TestUpdateReplicationFactorFails(t *testing.T) {
	t.Parallel()

	err := UpdateReplicationFactor(&Topic{ReplicationFactor: 2}, &Topic{ReplicationFactor: 3})
	require.ErrorContains(t, err, "from 3 to 2")
}

func TestToObservation(t *testing.T) {
	t.Parallel()

	strPtr := func(s string) *string { return &s }

	tpc := &Topic{
		ID:                "abc-123",
		ReplicationFactor: 3,
		Partitions:        12,
		Config: map[string]*string{
			configKeyRetentionMs: strPtr("86400000"),
			"cleanup.policy":     strPtr("delete"),
		},
	}

	got := tpc.ToObservation()

	assert.Equal(t, tpc.ID, got.ID)
	assert.Equal(t, int(tpc.ReplicationFactor), got.ReplicationFactor)
	assert.Equal(t, int(tpc.Partitions), got.Partitions)
	assert.Equal(t, tpc.Config, got.Config)
}
