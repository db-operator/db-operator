// Copyright 2026 DB-Operator Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package helpers

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/db-operator/db-operator/v2/pkg/consts"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// CreateOrUpdateOwned works like controllerutil.CreateOrUpdate, but also claims
// the object for the owner with a pair of used-by labels. db-operator never edits
// an object claimed by another resource, and uses the labels to find the
// resource an object belongs to.
// With cleanup, the owner also becomes an owner of the object,
// so the object is garbage collected together with it.
func CreateOrUpdateOwned(ctx context.Context, c client.Client, owner client.Object, cleanup bool, obj client.Object, mutate controllerutil.MutateFn) (controllerutil.OperationResult, error) {
	usedBy, err := usedByLabels(c.Scheme(), owner)
	if err != nil {
		return controllerutil.OperationResultNone, err
	}

	return controllerutil.CreateOrUpdate(ctx, c, obj, func() error {
		if isClaimed(obj) && !isClaimedBy(obj, usedBy) {
			return errNotClaimedBy(obj, owner)
		}
		if err := mutate(); err != nil {
			return err
		}
		labels := maps.Clone(obj.GetLabels())
		if labels == nil {
			labels = map[string]string{}
		}
		maps.Copy(labels, usedBy)
		obj.SetLabels(labels)

		return syncOwnerReference(c.Scheme(), owner, cleanup, obj)
	})
}

// ReleaseOwned removes the owner's claim from the object, so it can be claimed again.
// The object itself is kept. It fails if the object isn't claimed by the owner.
func ReleaseOwned(ctx context.Context, c client.Client, owner client.Object, obj client.Object) error {
	if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return err
	}
	usedBy, err := usedByLabels(c.Scheme(), owner)
	if err != nil {
		return err
	}
	if !isClaimedBy(obj, usedBy) {
		return errNotClaimedBy(obj, owner)
	}

	labels := obj.GetLabels()
	delete(labels, consts.USED_BY_KIND_LABEL_KEY)
	delete(labels, consts.USED_BY_NAME_LABEL_KEY)
	obj.SetLabels(labels)

	return c.Update(ctx, obj)
}

// The kind is taken from the scheme, because objects read
// with a typed client may come without their TypeMeta.
func usedByLabels(scheme *runtime.Scheme, owner client.Object) (map[string]string, error) {
	gvk, err := apiutil.GVKForObject(owner, scheme)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		consts.USED_BY_KIND_LABEL_KEY: gvk.Kind,
		consts.USED_BY_NAME_LABEL_KEY: owner.GetName(),
	}, nil
}

func isClaimed(obj client.Object) bool {
	_, ok := obj.GetLabels()[consts.USED_BY_KIND_LABEL_KEY]
	return ok
}

func isClaimedBy(obj client.Object, usedBy map[string]string) bool {
	labels := obj.GetLabels()
	return labels[consts.USED_BY_KIND_LABEL_KEY] == usedBy[consts.USED_BY_KIND_LABEL_KEY] &&
		labels[consts.USED_BY_NAME_LABEL_KEY] == usedBy[consts.USED_BY_NAME_LABEL_KEY]
}

func syncOwnerReference(scheme *runtime.Scheme, owner client.Object, cleanup bool, obj client.Object) error {
	if cleanup {
		return controllerutil.SetOwnerReference(owner, obj, scheme)
	}
	refs := slices.DeleteFunc(obj.GetOwnerReferences(), func(ref metav1.OwnerReference) bool {
		return ref.UID == owner.GetUID()
	})
	obj.SetOwnerReferences(refs)
	return nil
}

func errNotClaimedBy(obj client.Object, owner client.Object) error {
	return fmt.Errorf("%s/%s is not used by %s, editing is not possible", obj.GetNamespace(), obj.GetName(), owner.GetName())
}
