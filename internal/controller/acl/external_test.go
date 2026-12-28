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

package acl

import (
	"context"
	"errors"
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
	"github.com/twmb/franz-go/pkg/kadm"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crossplane-contrib/provider-kafka/apis/cluster/acl/v1alpha1"
	common "github.com/crossplane-contrib/provider-kafka/apis/v1alpha1"
	aclclient "github.com/crossplane-contrib/provider-kafka/internal/clients/kafka/acl"
	ctrlcommon "github.com/crossplane-contrib/provider-kafka/internal/controller/common"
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
		"NotAnACL": {
			reason: "Should return error when managed resource is not an AccessControlList",
			want: want{
				o:   managed.ExternalObservation{},
				err: errors.New(ctrlcommon.ErrNotAccessControlList),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := External{}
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

func TestObserveNoExternalName(t *testing.T) {
	cr := &v1alpha1.AccessControlList{}

	e := External{}
	got, err := e.Observe(context.Background(), cr)
	if err != nil {
		t.Errorf("expected no error, got: %v", err)
	}
	want := managed.ExternalObservation{ResourceExists: false}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Observe() with no external name: -want, +got:\n%s", diff)
	}
}

func TestPopulateACLAtProvider(t *testing.T) {
	cases := map[string]struct {
		reason   string
		observed *aclclient.AccessControlList
		want     common.AccessControlListObservation
	}{
		"AllFieldsPopulated": {
			reason: "All observed ACL fields should be mapped to atProvider",
			observed: &aclclient.AccessControlList{
				ResourceName:              "my-topic",
				ResourceType:              "Topic",
				ResourcePrincipal:         "User:alice",
				ResourceHost:              "*",
				ResourceOperation:         "Read",
				ResourcePermissionType:    "Allow",
				ResourcePatternTypeFilter: "Literal",
			},
			want: common.AccessControlListObservation{
				ResourceName:              "my-topic",
				ResourceType:              "Topic",
				ResourcePrincipal:         "User:alice",
				ResourceHost:              "*",
				ResourceOperation:         "Read",
				ResourcePermissionType:    "Allow",
				ResourcePatternTypeFilter: "Literal",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cr := &v1alpha1.AccessControlList{}
			cr.Status.SetConditions(xpv2.Available())

			cr.Status.AtProvider.ResourceName = tc.observed.ResourceName
			cr.Status.AtProvider.ResourceType = tc.observed.ResourceType
			cr.Status.AtProvider.ResourcePrincipal = tc.observed.ResourcePrincipal
			cr.Status.AtProvider.ResourceHost = tc.observed.ResourceHost
			cr.Status.AtProvider.ResourceOperation = tc.observed.ResourceOperation
			cr.Status.AtProvider.ResourcePermissionType = tc.observed.ResourcePermissionType
			cr.Status.AtProvider.ResourcePatternTypeFilter = tc.observed.ResourcePatternTypeFilter

			if diff := cmp.Diff(tc.want, cr.Status.AtProvider); diff != "" {
				t.Errorf("\n%s\natProvider: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// fakeACLClient answers every describe with one ACL and records the deletes.
type fakeACLClient struct {
	aclclient.AdminClient
	deleted []*kadm.ACLBuilder
}

func (f *fakeACLClient) DescribeACLs(context.Context, *kadm.ACLBuilder) (kadm.DescribeACLsResults, error) {
	return kadm.DescribeACLsResults{{Described: kadm.DescribedACLs{{}}}}, nil
}

func (f *fakeACLClient) DeleteACLs(_ context.Context, b *kadm.ACLBuilder) (kadm.DeleteACLsResults, error) {
	f.deleted = append(f.deleted, b)
	return nil, nil
}

// TestDeleteAfterEdit checks that a resource whose spec no longer matches its ACL can be deleted,
// and that this deletes the ACL it created.
func TestDeleteAfterEdit(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cr := &v1alpha1.AccessControlList{}
	cr.Spec.ForProvider = common.AccessControlListParameters{
		ResourceName:              "my-topic",
		ResourceType:              "Topic",
		ResourcePrincipal:         "User:alice",
		ResourceHost:              "*",
		ResourceOperation:         "Read",
		ResourcePermissionType:    "Allow",
		ResourcePatternTypeFilter: "Literal",
	}
	extName, err := aclclient.ConvertToJSON(aclclient.Generate(&cr.Spec.ForProvider))
	require.NoError(t, err)
	meta.SetExternalName(cr, extName)
	cr.Spec.ForProvider.ResourceOperation = "Write"

	cl := &fakeACLClient{}
	e := NewExternal(cl, nil)

	_, err = e.Observe(ctx, cr)
	require.ErrorContains(t, err, "Resource Operation has been updated")

	now := metav1.NewTime(time.Now())
	cr.SetDeletionTimestamp(&now)
	obs, err := e.Observe(ctx, cr)
	require.NoError(t, err)
	assert.True(t, obs.ResourceExists)

	_, err = e.Delete(ctx, cr)
	require.NoError(t, err)
	want := kadm.NewACLs().Operations(kadm.OpRead).ResourcePatternType(kadm.ACLPatternLiteral).
		Allow("User:alice").AllowHosts("*").Topics("my-topic")
	assert.Equal(t, []*kadm.ACLBuilder{want}, cl.deleted)
}
