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

// Package acl holds the AccessControlList controller logic shared by the
// cluster and namespaced scopes.
package acl

import (
	"context"
	"errors"
	"fmt"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	commonv1alpha1 "github.com/crossplane-contrib/provider-kafka/apis/v1alpha1"
	kafkaacl "github.com/crossplane-contrib/provider-kafka/internal/clients/kafka/acl"
	"github.com/crossplane-contrib/provider-kafka/internal/controller/common"
)

// Resource is an AccessControlList managed resource of either scope.
type Resource interface {
	resource.Managed
	GetACLParameters() *commonv1alpha1.AccessControlListParameters
	GetACLObservation() *commonv1alpha1.AccessControlListObservation
}

const errSaveExternalName = "cannot save the external name"

// External observes, creates, replaces and deletes a Kafka ACL.
type External struct {
	kafkaClient kafkaacl.AdminClient
	kube        client.Client
	release     func()
}

// NewExternal returns an External that uses cl and kube, and calls release on Disconnect.
func NewExternal(cl kafkaacl.AdminClient, kube client.Client, release func()) *External {
	return &External{kafkaClient: cl, kube: kube, release: release}
}

// Disconnect releases the cached client.
func (e *External) Disconnect(_ context.Context) error {
	e.kafkaClient = nil
	if e.release != nil {
		e.release()
	}
	return nil
}

// Observe reports whether the ACL exists and matches the spec.
func (e *External) Observe(ctx context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
	cr, ok := mg.(Resource)
	if !ok {
		return managed.ExternalObservation{}, errors.New(common.ErrNotAccessControlList)
	}

	// Check if the external name is set, to determine if ACL has been created or not
	ext := meta.GetExternalName(cr)
	if ext == "" {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}

	extName, err := kafkaacl.ConvertFromJSON(ext)
	if err != nil {
		return managed.ExternalObservation{}, fmt.Errorf("could not convert external name from JSON: %w", err)
	}
	desired := kafkaacl.Generate(cr.GetACLParameters())
	if !kafkaacl.CompareAcls(*extName, *desired) && !meta.WasDeleted(cr) {
		return managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: false}, nil
	}

	// An Update that failed halfway can leave both ACLs in Kafka, so the resource is gone only when neither exists.
	ae, err := e.firstExisting(ctx, extName, desired)
	if err != nil {
		return managed.ExternalObservation{}, err
	}
	if ae == nil {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}

	setObservation(cr, ae)
	cr.SetConditions(xpv2.Available())

	return managed.ExternalObservation{
		ResourceExists:          true,
		ResourceUpToDate:        true,
		ResourceLateInitialized: false,
	}, nil
}

// firstExisting returns the first of acls that Kafka has, or nil.
func (e *External) firstExisting(ctx context.Context, acls ...*kafkaacl.AccessControlList) (*kafkaacl.AccessControlList, error) {
	for _, acl := range acls {
		found, err := kafkaacl.List(ctx, e.kafkaClient, acl)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", common.ErrListACL, err)
		}
		if found != nil {
			return found, nil
		}
	}
	return nil, nil
}

// setObservation copies the ACL to the status.
func setObservation(cr Resource, acl *kafkaacl.AccessControlList) {
	obs := cr.GetACLObservation()
	obs.ResourceName = acl.ResourceName
	obs.ResourceType = acl.ResourceType
	obs.ResourcePrincipal = acl.ResourcePrincipal
	obs.ResourceHost = acl.ResourceHost
	obs.ResourceOperation = acl.ResourceOperation
	obs.ResourcePermissionType = acl.ResourcePermissionType
	obs.ResourcePatternTypeFilter = acl.ResourcePatternTypeFilter
}

// Create creates the ACL and stores it as JSON in the external name.
func (e *External) Create(ctx context.Context, mg resource.Managed) (managed.ExternalCreation, error) {
	cr, ok := mg.(Resource)
	if !ok {
		return managed.ExternalCreation{}, errors.New(common.ErrNotAccessControlList)
	}

	generated := kafkaacl.Generate(cr.GetACLParameters())
	extName, err := kafkaacl.ConvertToJSON(generated)
	if err != nil {
		return managed.ExternalCreation{}, fmt.Errorf("could not convert external name to JSON: %w", err)
	}
	// Always set the external name to the JSON form to ensure it's valid,
	// even if it was previously set to a non-JSON value (e.g., by default initializers).
	meta.SetExternalName(cr, extName)
	return managed.ExternalCreation{}, kafkaacl.Create(ctx, e.kafkaClient, generated)
}

// Update replaces the ACL in the external name with the one in the spec, because Kafka cannot edit an ACL.
// It creates the new ACL first so that access is not interrupted.
// The external name changes last: if a step fails, the next reconcile repeats them all.
func (e *External) Update(ctx context.Context, mg resource.Managed) (managed.ExternalUpdate, error) {
	cr, ok := mg.(Resource)
	if !ok {
		return managed.ExternalUpdate{}, errors.New(common.ErrNotAccessControlList)
	}

	old, err := kafkaacl.ConvertFromJSON(meta.GetExternalName(cr))
	if err != nil {
		return managed.ExternalUpdate{}, fmt.Errorf("could not convert external name from JSON: %w", err)
	}
	desired := kafkaacl.Generate(cr.GetACLParameters())
	extName, err := kafkaacl.ConvertToJSON(desired)
	if err != nil {
		return managed.ExternalUpdate{}, fmt.Errorf("could not convert external name to JSON: %w", err)
	}

	if err := kafkaacl.Create(ctx, e.kafkaClient, desired); err != nil {
		return managed.ExternalUpdate{}, err
	}
	if !kafkaacl.SameInKafka(*old, *desired) {
		if err := e.deleteIfExists(ctx, old); err != nil {
			return managed.ExternalUpdate{}, err
		}
	}

	// The reconciler saves only the status after an Update, so save the annotation here.
	meta.SetExternalName(cr, extName)
	if err := e.kube.Update(ctx, cr); err != nil {
		return managed.ExternalUpdate{}, fmt.Errorf("%s: %w", errSaveExternalName, err)
	}

	// Saving the resource resets the status in memory, so set it afterwards.
	setObservation(cr, desired)
	cr.SetConditions(xpv2.Available())
	return managed.ExternalUpdate{}, nil
}

// Delete deletes the ACL in the external name, and the one in the spec in case an Update failed halfway.
func (e *External) Delete(ctx context.Context, mg resource.Managed) (managed.ExternalDelete, error) {
	cr, ok := mg.(Resource)
	if !ok {
		return managed.ExternalDelete{}, errors.New(common.ErrNotAccessControlList)
	}
	cr.SetConditions(xpv2.Deleting())

	acl, err := kafkaacl.ConvertFromJSON(meta.GetExternalName(cr))
	if err != nil {
		return managed.ExternalDelete{}, fmt.Errorf("could not convert external name from JSON: %w", err)
	}
	if err := e.deleteIfExists(ctx, acl); err != nil {
		return managed.ExternalDelete{}, err
	}
	return managed.ExternalDelete{}, e.deleteIfExists(ctx, kafkaacl.Generate(cr.GetACLParameters()))
}

// deleteIfExists also skips an ACL with filter-only values, which List reports as missing and Delete rejects.
func (e *External) deleteIfExists(ctx context.Context, acl *kafkaacl.AccessControlList) error {
	found, err := e.firstExisting(ctx, acl)
	if err != nil || found == nil {
		return err
	}
	return kafkaacl.Delete(ctx, e.kafkaClient, acl)
}
