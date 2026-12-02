/*
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package v1

import (
	"context"
	"errors"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	kindarocksv1 "github.com/db-operator/db-operator/v2/api/v1"
	"github.com/db-operator/db-operator/v2/pkg/consts"
)

// nolint:unused
// log is for logging in this package.
var dbinstancelog = logf.Log.WithName("dbinstance-resource")

var (
	ErrNilAuth            = errors.New(".spec.auth can't be nil")
	ErrAllPrivileges      = errors.New("it's not allowed to grant ALL PRIVILEGES")
	ErrNilPassword        = errors.New(".spec.auth.password can't be nil")
	ErrPasswordNotFromSec = errors.New("password can only be read from a secret")
)

// SetupDbInstanceWebhookWithManager registers the webhook for DbInstance in the manager.
func SetupDbInstanceWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &kindarocksv1.DbInstance{}).
		WithValidator(&DbInstanceCustomValidator{}).
		WithDefaulter(&DbInstanceCustomDefaulter{}).
		Complete()
}

// +kubebuilder:webhook:path=/mutate-kinda-rocks-v1-dbinstance,mutating=true,failurePolicy=fail,sideEffects=None,groups=kinda.rocks,resources=dbinstances,verbs=create;update,versions=v1,name=mdbinstance-v1.kb.io,admissionReviewVersions=v1

// DbInstanceCustomDefaulter struct is responsible for setting default values on the custom resource of the
// Kind DbInstance when those are created or updated.
type DbInstanceCustomDefaulter struct{}

// Default implements webhook.CustomDefaulter so a webhook will be registered for the Kind DbInstance.
func (d *DbInstanceCustomDefaulter) Default(_ context.Context, obj *kindarocksv1.DbInstance) error {
	dbinstancelog.Info("Defaulting for DbInstance", "name", obj.GetName())
	return nil
}

// +kubebuilder:webhook:path=/validate-kinda-rocks-v1-dbinstance,mutating=false,failurePolicy=fail,sideEffects=None,groups=kinda.rocks,resources=dbinstances,verbs=create;update,versions=v1,name=vdbinstance-v1.kb.io,admissionReviewVersions=v1

// DbInstanceCustomValidator struct is responsible for validating the DbInstance resource
// when it is created, updated, or deleted.
type DbInstanceCustomValidator struct{}

func validateSpec(spec *kindarocksv1.DbInstanceSpec) error {
	if spec.Auth == nil {
		return ErrNilAuth
	}

	if err := validateAllowedPrivileges(spec.AllowedPrivileges); err != nil {
		return err
	}

	if err := validatePasswordValue(spec.Auth.Password); err != nil {
		return err
	}

	return nil
}

// Password value should be always retrieved from a secret
func validatePasswordValue(val *kindarocksv1.ValueSource) error {
	if val == nil {
		return ErrNilPassword
	}
	if val.Value != nil {
		return ErrPasswordNotFromSec
	}

	if val.ValueFrom != nil && val.ValueFrom.ConfigMapKeyRef != nil {
		return ErrPasswordNotFromSec
	}

	return nil
}

func validateAllowedPrivileges(privileges []kindarocksv1.DbInstanceAllowedPrivileges) error {
	for _, privilege := range privileges {
		for _, role := range privilege.Roles {
			// Normalize whitespace (spaces, tabs, newlines, leading/trailing) so
			// that variants of "ALL PRIVILEGES" cannot bypass the check.
			normalized := strings.ToUpper(strings.Join(strings.Fields(role), " "))
			if normalized == consts.ALL_PRIVILEGES {
				return ErrAllPrivileges
			}
		}
	}
	return nil
}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type DbInstance.
func (v *DbInstanceCustomValidator) ValidateCreate(_ context.Context, obj *kindarocksv1.DbInstance) (admission.Warnings, error) {
	dbinstancelog.Info("Validation for DbInstance upon creation", "name", obj.GetName())
	if err := validateSpec(&obj.Spec); err != nil {
		return nil, err
	}

	return nil, nil
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type DbInstance.
func (v *DbInstanceCustomValidator) ValidateUpdate(_ context.Context, oldObj, newObj *kindarocksv1.DbInstance) (admission.Warnings, error) {
	dbinstancelog.Info("Validation for DbInstance upon update", "name", newObj.GetName())
	if newObj.DeletionTimestamp != nil || equality.Semantic.DeepEqual(oldObj.Spec, newObj.Spec) {
		return nil, nil
	}

	if err := validateSpec(&newObj.Spec); err != nil {
		return nil, err
	}

	return nil, nil
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type DbInstance.
func (v *DbInstanceCustomValidator) ValidateDelete(_ context.Context, obj *kindarocksv1.DbInstance) (admission.Warnings, error) {
	dbinstancelog.Info("Validation for DbInstance upon deletion", "name", obj.GetName())
	var warnings []string
	if obj.Status.ServerStatus != nil {
		if obj.Status.ServerStatus.ManagedDatabasesCount != 0 {
			warnings = append(warnings, "There are managed database on the instance, they needs to be cleaned up manually")
		}
	}

	return warnings, nil
}
