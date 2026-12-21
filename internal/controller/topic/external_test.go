/*
Copyright 2026 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package topic

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/crossplane-contrib/provider-kafka/apis/cluster/topic/v1alpha1"
	common "github.com/crossplane-contrib/provider-kafka/apis/v1alpha1"
	"github.com/crossplane-contrib/provider-kafka/internal/clients/kafka"
	kafkatopic "github.com/crossplane-contrib/provider-kafka/internal/clients/kafka/topic"
	ctrlcommon "github.com/crossplane-contrib/provider-kafka/internal/controller/common"
)

const (
	testTopicID     = "abc-123"
	testRetentionMS = "retention.ms"
)

func TestObserveWrongType(t *testing.T) {
	type want struct {
		o   managed.ExternalObservation
		err error
	}

	cases := map[string]struct {
		reason string
		want   want
	}{
		"NotATopic": {
			reason: "Should return error when managed resource is not a Topic",
			want: want{
				o:   managed.ExternalObservation{},
				err: errors.New(ctrlcommon.ErrNotTopic),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := &External{}
			got, err := e.Observe(context.Background(), &fake.Managed{})
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Observe(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.o, got); diff != "" {
				t.Errorf("\n%s\ne.Observe(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// TestObserveFirstReconcileNotUpToDate verifies that when status.AtProvider.ID
// is empty (first reconcile, before AddFinalizer persists status), Observe
// returns ResourceUpToDate=false even when spec matches the observed topic.
// This forces an Update call after AddFinalizer, re-populating the status that
// AddFinalizer's full-object Update would otherwise reset.
func TestObserveFirstReconcileNotUpToDate(t *testing.T) {
	t.Parallel()

	strPtr := func(s string) *string { return &s }

	cases := map[string]struct {
		reason       string
		existingID   string
		spec         common.TopicParameters
		observed     *kafkatopic.Topic
		wantUpToDate bool
	}{
		"EmptyID_SpecMatchesObserved": {
			reason:     "First reconcile (empty ID) must return not-up-to-date to force Update after AddFinalizer",
			existingID: "",
			spec: common.TopicParameters{
				ReplicationFactor: 3,
				Partitions:        6,
				Config:            map[string]*string{testRetentionMS: strPtr("86400000")},
			},
			observed: &kafkatopic.Topic{
				ID:                testTopicID,
				ReplicationFactor: 3,
				Partitions:        6,
				Config:            map[string]*string{testRetentionMS: strPtr("86400000")},
			},
			wantUpToDate: false,
		},
		"PopulatedID_SpecMatchesObserved": {
			reason:     "Subsequent reconcile (populated ID) with matching spec should be up-to-date",
			existingID: testTopicID,
			spec: common.TopicParameters{
				ReplicationFactor: 3,
				Partitions:        6,
				Config:            map[string]*string{testRetentionMS: strPtr("86400000")},
			},
			observed: &kafkatopic.Topic{
				ID:                testTopicID,
				ReplicationFactor: 3,
				Partitions:        6,
				Config:            map[string]*string{testRetentionMS: strPtr("86400000")},
			},
			wantUpToDate: true,
		},
		"PopulatedID_SpecDiffers": {
			reason:     "Subsequent reconcile with different spec should not be up-to-date",
			existingID: testTopicID,
			spec: common.TopicParameters{
				ReplicationFactor: 3,
				Partitions:        12,
			},
			observed: &kafkatopic.Topic{
				ID:                testTopicID,
				ReplicationFactor: 3,
				Partitions:        6,
			},
			wantUpToDate: false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cr := &v1alpha1.Topic{}
			cr.Spec.ForProvider = tc.spec
			cr.Status.AtProvider.ID = tc.existingID

			statusPopulated := cr.Status.AtProvider.ID != ""

			got := isResourceUpToDate(cr, statusPopulated, tc.observed)

			assert.Equal(t, tc.wantUpToDate, got, tc.reason)
		})
	}
}

func TestPopulateTopicAtProvider(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	cases := map[string]struct {
		reason   string
		observed *kafkatopic.Topic
		want     common.TopicObservation
	}{
		"AllFieldsPopulated": {
			reason: "All observed fields should be mapped to atProvider",
			observed: &kafkatopic.Topic{
				ID:                testTopicID,
				ReplicationFactor: 3,
				Partitions:        12,
				Config: map[string]*string{
					testRetentionMS:  strPtr("86400000"),
					"cleanup.policy": strPtr("delete"),
				},
			},
			want: common.TopicObservation{
				ID:                testTopicID,
				ReplicationFactor: 3,
				Partitions:        12,
				Config: map[string]*string{
					testRetentionMS:  strPtr("86400000"),
					"cleanup.policy": strPtr("delete"),
				},
			},
		},
		"MinimalFields": {
			reason: "Observation should work with minimal data and nil config",
			observed: &kafkatopic.Topic{
				ID:                "def-456",
				ReplicationFactor: 1,
				Partitions:        1,
			},
			want: common.TopicObservation{
				ID:                "def-456",
				ReplicationFactor: 1,
				Partitions:        1,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cr := &v1alpha1.Topic{}
			cr.Status.SetConditions(xpv2.Available())

			cr.Status.AtProvider = tc.observed.ToObservation()

			if diff := cmp.Diff(tc.want, cr.Status.AtProvider); diff != "" {
				t.Errorf("\n%s\natProvider: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSetConfigIgnored(t *testing.T) {
	t.Parallel()

	v := "1"
	observed := &kafkatopic.Topic{Config: map[string]*string{testRetentionMS: &v}}
	removed := map[string]*string{testRetentionMS: &v, "message.format.version": &v}
	valid := map[string]*string{testRetentionMS: &v}

	cases := map[string]struct {
		reason     string
		spec       map[string]*string
		previously corev1.ConditionStatus
		want       corev1.ConditionStatus
	}{
		"ValidSpec_NoCondition": {
			reason: "A topic that never had unknown keys must not get the condition",
			spec:   valid,
			want:   corev1.ConditionUnknown,
		},
		"UnknownKey_True": {
			reason: "A spec key the broker doesn't describe must set the condition",
			spec:   removed,
			want:   corev1.ConditionTrue,
		},
		"KeyRemovedFromSpec_False": {
			reason:     "Dropping the unknown key from the spec must clear the condition",
			spec:       valid,
			previously: corev1.ConditionTrue,
			want:       corev1.ConditionFalse,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cr := &v1alpha1.Topic{}
			if tc.previously != "" {
				setConfigIgnored(cr, &kafkatopic.Topic{})
				cr.Spec.ForProvider.Config = removed
				setConfigIgnored(cr, observed)
				require.Equal(t, tc.previously, cr.GetCondition(TypeConfigIgnored).Status)
			}
			cr.Spec.ForProvider.Config = tc.spec

			setConfigIgnored(cr, observed)

			got := cr.GetCondition(TypeConfigIgnored)
			assert.Equal(t, tc.want, got.Status, tc.reason)
			if tc.want == corev1.ConditionTrue {
				assert.Contains(t, got.Message, "message.format.version")
			}
		})
	}
}

// TestObserveConfigIgnored runs Observe against a live broker, so it covers the wiring between the
// broker's DescribeConfigs response, the drift check and the ConfigIgnored condition.
// It needs a Kafka 4.x broker (make test), which no longer describes message.format.version.
func TestObserveConfigIgnored(t *testing.T) {
	data := []byte(os.Getenv("KAFKA_CONFIG"))
	if len(data) == 0 {
		t.Skip("KAFKA_CONFIG not set, skipping integration test")
	}

	ctx := context.Background()
	client, err := kafka.NewAdminClient(ctx, data, nil)
	require.NoError(t, err, "failed to create admin client")

	const (
		topicName  = "test-observe-config-ignored"
		removedKey = "message.format.version"
	)
	require.NoError(t, kafkatopic.Create(ctx, client, &kafkatopic.Topic{Name: topicName, Partitions: 1, ReplicationFactor: 1}))
	t.Cleanup(func() { _ = kafkatopic.Delete(ctx, client, topicName) })

	// KRaft metadata propagation can delay topic visibility after creation.
	var observed *kafkatopic.Topic
	require.Eventually(t, func() bool {
		observed, err = kafkatopic.Get(ctx, client, topicName)
		return err == nil
	}, 10*time.Second, 200*time.Millisecond, "topic not visible after creation")
	if _, ok := observed.Config[removedKey]; ok {
		t.Skipf("broker still describes %s, it predates Kafka 4.0", removedKey)
	}

	formatVersion := "3.0-IV1"
	cr := &v1alpha1.Topic{}
	meta.SetExternalName(cr, topicName)
	cr.Spec.ForProvider = common.TopicParameters{
		ReplicationFactor: 1,
		Partitions:        1,
		Config:            map[string]*string{removedKey: &formatVersion},
	}
	e := NewExternal(client, nil)

	// The first Observe populates status.atProvider; the second one reports drift.
	_, err = e.Observe(ctx, cr)
	require.NoError(t, err)
	obs, err := e.Observe(ctx, cr)
	require.NoError(t, err)

	assert.True(t, obs.ResourceExists)
	assert.True(t, obs.ResourceUpToDate, "a key the broker doesn't know must not count as drift")
	c := cr.GetCondition(TypeConfigIgnored)
	assert.Equal(t, corev1.ConditionTrue, c.Status)
	assert.Equal(t, ReasonUnknownToBroker, c.Reason)
	assert.Contains(t, c.Message, removedKey)

	cr.Spec.ForProvider.Config = nil
	_, err = e.Observe(ctx, cr)
	require.NoError(t, err)
	assert.Equal(t, corev1.ConditionFalse, cr.GetCondition(TypeConfigIgnored).Status,
		"removing the key from the spec must clear the condition")
}
