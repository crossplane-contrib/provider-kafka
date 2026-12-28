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
	"fmt"
	"testing"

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
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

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

// fakeACLClient keeps ACLs in memory. ACLs built from the same values share a key.
type fakeACLClient struct {
	acls      map[string]bool
	deleteErr error
}

func aclKey(b *kadm.ACLBuilder) string { return fmt.Sprintf("%+v", *b) }

func (f *fakeACLClient) CreateACLs(_ context.Context, b *kadm.ACLBuilder) (kadm.CreateACLsResults, error) {
	f.acls[aclKey(b)] = true
	return kadm.CreateACLsResults{{Principal: "User:alice"}}, nil
}

func (f *fakeACLClient) DescribeACLs(_ context.Context, b *kadm.ACLBuilder) (kadm.DescribeACLsResults, error) {
	if !f.acls[aclKey(b)] {
		return nil, nil
	}
	return kadm.DescribeACLsResults{{Described: kadm.DescribedACLs{{}}}}, nil
}

func (f *fakeACLClient) DeleteACLs(_ context.Context, b *kadm.ACLBuilder) (kadm.DeleteACLsResults, error) {
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	delete(f.acls, aclKey(b))
	return nil, nil
}

// has reports whether Kafka holds exactly the given ACLs.
func (f *fakeACLClient) has(t *testing.T, want ...*kadm.ACLBuilder) {
	t.Helper()
	keys := map[string]bool{}
	for _, b := range want {
		keys[aclKey(b)] = true
	}
	assert.Equal(t, keys, f.acls)
}

func topicACL(op kadm.ACLOperation) *kadm.ACLBuilder {
	return kadm.NewACLs().Operations(op).ResourcePatternType(kadm.ACLPatternLiteral).
		Allow("User:alice").AllowHosts("*").Topics("my-topic")
}

// newEdited returns a resource that created the ACL old and whose spec was edited afterwards.
func newEdited(t *testing.T, old common.AccessControlListParameters, edit func(*common.AccessControlListParameters)) (*External, *fakeACLClient, *v1alpha1.AccessControlList) {
	t.Helper()
	cr := &v1alpha1.AccessControlList{Name: "acl"}
	cr.Spec.ForProvider = old
	extName, err := aclclient.ConvertToJSON(aclclient.Generate(&old))
	require.NoError(t, err)
	meta.SetExternalName(cr, extName)
	edit(&cr.Spec.ForProvider)

	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha1.SchemeBuilder.AddToScheme(scheme))
	kube := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithStatusSubresource(cr).Build()
	require.NoError(t, kube.Get(context.Background(), client.ObjectKeyFromObject(cr), cr))

	cl := &fakeACLClient{acls: map[string]bool{}}
	return NewExternal(cl, kube, nil), cl, cr
}

var readACL = common.AccessControlListParameters{
	ResourceName:              "my-topic",
	ResourceType:              "Topic",
	ResourcePrincipal:         "User:alice",
	ResourceHost:              "*",
	ResourceOperation:         "Read",
	ResourcePermissionType:    "Allow",
	ResourcePatternTypeFilter: "Literal",
}

func toWrite(p *common.AccessControlListParameters) { p.ResourceOperation = "Write" }

// TestEditReplacesACL also covers a replacement that fails halfway, which must be retried.
func TestEditReplacesACL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, cl, cr := newEdited(t, readACL, toWrite)
	cl.acls[aclKey(topicACL(kadm.OpRead))] = true

	cl.deleteErr = errors.New("boom")
	_, err := e.Update(ctx, cr)
	require.ErrorIs(t, err, cl.deleteErr)
	cl.has(t, topicACL(kadm.OpRead), topicACL(kadm.OpWrite))
	obs, err := e.Observe(ctx, cr)
	require.NoError(t, err)
	assert.Equal(t, managed.ExternalObservation{ResourceExists: true}, obs)

	cl.deleteErr = nil
	_, err = e.Update(ctx, cr)
	require.NoError(t, err)
	cl.has(t, topicACL(kadm.OpWrite))
	assert.Equal(t, "Write", cr.Status.AtProvider.ResourceOperation)

	saved := &v1alpha1.AccessControlList{}
	require.NoError(t, e.kube.Get(ctx, client.ObjectKeyFromObject(cr), saved))
	obs, err = e.Observe(ctx, saved)
	require.NoError(t, err)
	assert.True(t, obs.ResourceExists && obs.ResourceUpToDate, "the new external name must be saved")
}

// TestEditKeepsSameACL covers edits that describe the same ACL in Kafka: deleting the old one would delete the new one.
func TestEditKeepsSameACL(t *testing.T) {
	t.Parallel()
	anyPermission, cluster := readACL, readACL
	anyPermission.ResourcePermissionType = "Any"
	cluster.ResourceType = "Cluster"

	for name, tc := range map[string]struct {
		old  common.AccessControlListParameters
		edit func(*common.AccessControlListParameters)
	}{
		"AnyToAllow":  {anyPermission, func(p *common.AccessControlListParameters) { p.ResourcePermissionType = "Allow" }},
		"ClusterName": {cluster, func(p *common.AccessControlListParameters) { p.ResourceName = "other" }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, cl, cr := newEdited(t, tc.old, tc.edit)
			_, err := e.Update(context.Background(), cr)
			require.NoError(t, err)
			assert.Len(t, cl.acls, 1)
		})
	}
}

// TestEditFilterOnlyACL checks that filter-only values can be replaced, although Kafka never had an ACL with them.
func TestEditFilterOnlyACL(t *testing.T) {
	t.Parallel()
	old := readACL
	old.ResourceOperation = "Any"
	e, cl, cr := newEdited(t, old, toWrite)
	_, err := e.Update(context.Background(), cr)
	require.NoError(t, err)
	cl.has(t, topicACL(kadm.OpWrite))
}

// TestDeleteAfterFailedEdit checks that deleting a resource leaves neither the old nor the new ACL in Kafka.
func TestDeleteAfterFailedEdit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, cl, cr := newEdited(t, readACL, toWrite)
	now := metav1.Now()
	cr.SetDeletionTimestamp(&now)

	for _, left := range [][]*kadm.ACLBuilder{
		{topicACL(kadm.OpRead)},
		{topicACL(kadm.OpWrite)},
		{topicACL(kadm.OpRead), topicACL(kadm.OpWrite)},
	} {
		for _, b := range left {
			cl.acls[aclKey(b)] = true
		}
		obs, err := e.Observe(ctx, cr)
		require.NoError(t, err)
		assert.True(t, obs.ResourceExists)

		_, err = e.Delete(ctx, cr)
		require.NoError(t, err)
		cl.has(t)
		obs, err = e.Observe(ctx, cr)
		require.NoError(t, err)
		assert.False(t, obs.ResourceExists)
	}
}
