/*
 * Copyright 2023 DB-Operator Authors
 *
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

package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"time"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	kindav1beta1 "github.com/db-operator/db-operator/v2/api/v1beta1"
	"github.com/db-operator/db-operator/v2/internal/controller/helpers"
	commonhelper "github.com/db-operator/db-operator/v2/internal/helpers/common"
	dbhelper "github.com/db-operator/db-operator/v2/internal/helpers/database"
	"github.com/db-operator/db-operator/v2/internal/utils/templates"
	"github.com/db-operator/db-operator/v2/pkg/consts"
	"github.com/db-operator/db-operator/v2/pkg/utils/database"
	"github.com/db-operator/db-operator/v2/pkg/utils/kci"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

var (
	conditionTypeDatabaseFound     = "DatabaseFound"
	conditionTypeDatabaseReady     = "DatabaseReady"
	conditionTypeInstanceFound     = "InstanceFound"
	conditionTypePrivilegesAllowed = "PrivilegesAllowed"
	conditionTypeUserSynced        = "UserSynced"
	conditionTypeTemplatesRendered = "TemplatesRendered"
)

const dbUserKind = "DbUser"

// DbUserReconciler reconciles a DbUser object
type DbUserReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Interval time.Duration
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=kinda.rocks,resources=dbusers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kinda.rocks,resources=dbusers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kinda.rocks,resources=dbusers/finalizers,verbs=update

// Reconcile a DbUser object
func (r *DbUserReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	reconcileRequeue := reconcile.Result{RequeueAfter: r.Interval}

	dbusercr := &kindav1beta1.DbUser{}
	if err := r.Get(ctx, req.NamespacedName, dbusercr); err != nil {
		if k8serrors.IsNotFound(err) {
			// Request object not found, could have been deleted after reconcile request.
			// Owned objects are automatically garbage collected. For additional cleanup logic use finalizers.
			// Return and don't requeue
			return ctrl.Result{}, nil
		}
		// Error reading the object - requeue the request.
		return ctrl.Result{}, err
	}

	original := dbusercr.DeepCopy()

	// Always patch the resource after the reconcile function.
	defer func() {
		if !reflect.DeepEqual(original.Status, dbusercr.Status) {
			err := r.Status().Patch(ctx, dbusercr, client.MergeFrom(original))
			// A deleted DbUser is gone once its finalizer is removed
			if client.IgnoreNotFound(err) != nil {
				log.Error(err, "Failed to update status")
			}
		}
	}()

	// If a reconciliation loop doesn't finish successfully,
	// the status will be set to false
	dbusercr.Status.Status = false

	dbcr := &kindav1beta1.Database{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: dbusercr.Namespace, Name: dbusercr.Spec.DatabaseRef}, dbcr); err != nil {
		log.Error(err, "Failed to get the database")
		r.setConditionFalse(dbusercr, conditionTypeDatabaseFound, "DatabaseNotFound", err)
		return ctrl.Result{}, err
	}
	r.setConditionTrue(dbusercr, conditionTypeDatabaseFound, "DatabaseFound", "Database is found")

	if dbusercr.IsDeleted() {
		if err := r.deleteDbUser(ctx, dbusercr, dbcr); err != nil {
			log.Error(err, "Failed to delete the user")
			r.setConditionFalse(dbusercr, conditionTypeUserSynced, "DeletionFailed", err)
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	// It's a normal state while the database is being created, so it's not an error
	if !dbcr.Status.Status {
		err := fmt.Errorf("database %s is not ready yet", dbcr.Name)
		r.setConditionFalse(dbusercr, conditionTypeDatabaseReady, "DatabaseNotReady", err)
		return reconcileRequeue, nil
	}
	r.setConditionTrue(dbusercr, conditionTypeDatabaseReady, "DatabaseReady", "Database is ready")

	instance := &kindav1.DbInstance{}
	if err := r.Get(ctx, types.NamespacedName{Name: dbcr.Spec.Instance}, instance); err != nil {
		log.Error(err, "Failed to get the instance")
		r.setConditionFalse(dbusercr, conditionTypeInstanceFound, "InstanceNotFound", err)
		return ctrl.Result{}, err
	}
	adminCred, err := r.getAdminCredentials(ctx, instance)
	if err != nil {
		log.Error(err, "Failed to get admin credentials")
		r.setConditionFalse(dbusercr, conditionTypeInstanceFound, "AdminCredentialsUnavailable", err)
		return ctrl.Result{}, err
	}
	r.setConditionTrue(dbusercr, conditionTypeInstanceFound, "InstanceFound", "Instance and its admin credentials are found")

	if err := checkExtraPrivileges(dbusercr, instance); err != nil {
		log.Error(err, "Extra privileges are not allowed")
		r.setConditionFalse(dbusercr, conditionTypePrivilegesAllowed, "PrivilegesNotAllowed", err)
		return ctrl.Result{}, err
	}
	r.setConditionTrue(dbusercr, conditionTypePrivilegesAllowed, "PrivilegesAllowed", "Extra privileges are allowed on the instance")

	userSecret, err := r.ensureDbUserSecret(ctx, dbusercr, dbcr)
	if err != nil {
		log.Error(err, "Failed to ensure the credentials secret")
		r.setConditionFalse(dbusercr, conditionTypeCredentialsFound, "SecretUnavailable", err)
		return ctrl.Result{}, err
	}
	creds, err := parseDbUserSecretData(dbcr.Status.Engine, userSecret.Data)
	if err != nil {
		log.Error(err, "Failed to parse the credentials secret")
		r.setConditionFalse(dbusercr, conditionTypeCredentialsFound, "SecretInvalid", err)
		return ctrl.Result{}, err
	}
	r.setConditionTrue(dbusercr, conditionTypeCredentialsFound, "CredentialsAvailable", "Credentials secret is ready")

	db, dbuser, err := dbhelper.FetchDatabaseData(ctx, dbcr, creds, instance)
	if err != nil {
		log.Error(err, "Failed to build the database connection data")
		r.setConditionFalse(dbusercr, conditionTypeUserSynced, "ConnectionDataInvalid", err)
		return ctrl.Result{}, err
	}
	existingUser := configureDbUser(ctx, dbusercr, dbuser, creds)

	_, forced := dbusercr.Annotations[consts.DATABASE_FORCE_FULL_RECONCILE]
	mustSync := forced || !isDbUserInSync(original, userSecret)
	// The password of an existing user is unknown, so it can't log in to be checked
	if !mustSync && !existingUser {
		if err := db.CheckStatus(ctx, dbuser); err != nil {
			log.Info("Health check failed, syncing the user", "error", err.Error())
			mustSync = true
		}
	}

	if mustSync {
		if err := r.syncDbUser(ctx, dbusercr, dbcr, db, dbuser, adminCred, existingUser); err != nil {
			log.Error(err, "Failed to sync the user")
			r.setConditionFalse(dbusercr, conditionTypeUserSynced, "SyncFailed", err)
			return ctrl.Result{}, err
		}
		// Removed only after a successful sync, so a failed pass keeps forcing
		if forced {
			if err := r.removeAnnotation(ctx, dbusercr, consts.DATABASE_FORCE_FULL_RECONCILE); err != nil {
				log.Error(err, "Failed to remove the force reconcile annotation")
				return ctrl.Result{}, err
			}
		}
	}
	r.setConditionTrue(dbusercr, conditionTypeUserSynced, "UserSynced", "User is synced with the database")

	if err := r.handleTemplatedCredentials(ctx, dbcr, dbusercr, dbuser); err != nil {
		log.Error(err, "Failed to render templated credentials")
		r.setConditionFalse(dbusercr, conditionTypeTemplatesRendered, "TemplatesFailed", err)
		return ctrl.Result{}, err
	}
	r.setConditionTrue(dbusercr, conditionTypeTemplatesRendered, "TemplatesRendered", "Templated credentials are rendered")

	dbusercr.Status.OperatorVersion = commonhelper.OperatorVersion
	dbusercr.Status.DatabaseName = dbusercr.Spec.DatabaseRef
	dbusercr.Status.UserName = creds.Username
	dbusercr.Status.AccessType = dbusercr.Spec.AccessType
	dbusercr.Status.ExtraPrivileges = dbusercr.Spec.ExtraPrivileges
	dbusercr.Status.GrantToAdmin = dbusercr.Spec.GrantToAdmin
	dbusercr.Status.ExistingUser = dbusercr.Spec.ExistingUser
	dbusercr.Status.SecretChecksum = commonhelper.GenerateChecksumSecretValue(userSecret)
	dbusercr.Status.Status = true
	return reconcileRequeue, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *DbUserReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kindav1beta1.DbUser{}).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(findDbUserForSecret),
		).
		Complete(r)
}

func findDbUserForSecret(_ context.Context, secret client.Object) []reconcile.Request {
	labels := secret.GetLabels()
	if labels[consts.USED_BY_KIND_LABEL_KEY] != dbUserKind {
		return nil
	}
	name, ok := labels[consts.USED_BY_NAME_LABEL_KEY]
	if !ok {
		return nil
	}
	return []reconcile.Request{
		{NamespacedName: types.NamespacedName{Namespace: secret.GetNamespace(), Name: name}},
	}
}

// isDbUserInSync reports whether the user in the database matches the spec and the secret,
// which is true when they are equal to what the last successful reconciliation applied.
// It must be given the DbUser as it was read, before the reconciliation changed its status.
func isDbUserInSync(dbusercr *kindav1beta1.DbUser, userSecret *corev1.Secret) bool {
	status := dbusercr.Status
	spec := dbusercr.Spec
	return status.Status &&
		status.DatabaseName == spec.DatabaseRef &&
		status.AccessType == spec.AccessType &&
		slices.Equal(status.ExtraPrivileges, spec.ExtraPrivileges) &&
		status.GrantToAdmin == spec.GrantToAdmin &&
		status.ExistingUser == spec.ExistingUser &&
		status.SecretChecksum == commonhelper.GenerateChecksumSecretValue(userSecret)
}

func checkExtraPrivileges(dbusercr *kindav1beta1.DbUser, instance *kindav1.DbInstance) error {
	for _, priv := range dbusercr.Spec.ExtraPrivileges {
		allowed, err := helpers.CheckAllowedPrivileges(priv, dbusercr.Namespace, instance.Spec.AllowedPrivileges)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("role %s is not allowed on the instance %s", priv, instance.Name)
		}
	}
	return nil
}

// ensureDbUserSecret makes sure the credentials secret exists and has the desired metadata.
// Credentials are generated only when the secret doesn't exist yet.
func (r *DbUserReconciler) ensureDbUserSecret(ctx context.Context, dbusercr *kindav1beta1.DbUser, dbcr *kindav1beta1.Database) (*corev1.Secret, error) {
	desired, err := r.getDbUserSecret(ctx, dbusercr)
	if k8serrors.IsNotFound(err) {
		dbName := fmt.Sprintf("%s-%s", dbusercr.Namespace, dbusercr.Spec.DatabaseRef)
		secretData, err := dbhelper.GenerateDatabaseSecretData(dbusercr.ObjectMeta, dbcr.Status.Engine, dbName, dbusercr.Spec.ExistingUser)
		if err != nil {
			return nil, err
		}
		desired = kci.SecretBuilder(dbusercr.Spec.SecretName, dbusercr.Namespace, secretData)
	} else if err != nil {
		return nil, err
	}

	// Extra metadata lets users configure labels and annotations
	// required by external controllers, such as secret reflectors.
	if metadata := dbusercr.Spec.Credentials.Metadata; metadata != nil {
		if len(metadata.ExtraLabels) > 0 {
			if desired.Labels == nil {
				desired.Labels = map[string]string{}
			}
			maps.Copy(desired.Labels, metadata.ExtraLabels)
		}
		if len(metadata.ExtraAnnotations) > 0 {
			if desired.Annotations == nil {
				desired.Annotations = map[string]string{}
			}
			maps.Copy(desired.Annotations, metadata.ExtraAnnotations)
		}
	}

	return r.applyDbUserSecret(ctx, dbusercr, desired)
}

// applyDbUserSecret writes the desired secret and claims it for the dbuser
func (r *DbUserReconciler) applyDbUserSecret(ctx context.Context, dbusercr *kindav1beta1.DbUser, desired *corev1.Secret) (*corev1.Secret, error) {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: desired.Name, Namespace: desired.Namespace}}
	_, err := helpers.CreateOrUpdateOwned(ctx, r.Client, dbusercr, dbusercr.IsCleanup(), secret, func() error {
		secret.Data = desired.Data
		secret.Labels = desired.Labels
		secret.Annotations = desired.Annotations
		return nil
	})
	return secret, err
}

// syncDbUser applies the user to the database
func (r *DbUserReconciler) syncDbUser(ctx context.Context, dbusercr *kindav1beta1.DbUser, dbcr *kindav1beta1.Database, db database.Database, dbuser, adminCred *database.DatabaseUser, existingUser bool) error {
	log := log.FromContext(ctx)
	switch {
	case existingUser:
		log.Info("Setting permissions for an existing user", "user", dbuser.Username)
		if err := database.SetPermissions(ctx, db, dbuser, adminCred); err != nil {
			return err
		}
		r.Recorder.Eventf(dbusercr, nil, corev1.EventTypeNormal, "PermissionsGranted", "SyncUser", "Granted permissions to the existing user %s", dbuser.Username)
	case !dbusercr.Status.Created:
		log.Info("Creating a user", "user", dbuser.Username)
		if err := database.CreateUser(ctx, db, dbuser, adminCred); err != nil {
			return err
		}
		r.Recorder.Eventf(dbusercr, nil, corev1.EventTypeNormal, "UserCreated", "SyncUser", "Created the user %s", dbuser.Username)
	default:
		log.Info("Updating a user", "user", dbuser.Username)
		if err := database.UpdateUser(ctx, db, dbuser, adminCred); err != nil {
			return err
		}
		r.Recorder.Eventf(dbusercr, nil, corev1.EventTypeNormal, "UserUpdated", "SyncUser", "Updated the user %s", dbuser.Username)
	}
	// Set right away, so a failure below doesn't make the next pass create the user again
	dbusercr.Status.Created = true

	finalizer := dbUserFinalizer(dbusercr)
	if err := r.addFinalizer(ctx, dbusercr, finalizer); err != nil {
		return err
	}
	return r.addFinalizer(ctx, dbcr, finalizer)
}

// deleteDbUser deletes the user from the database, or revokes permissions of an existing user,
// releases the credentials secret and removes the finalizers
func (r *DbUserReconciler) deleteDbUser(ctx context.Context, dbusercr *kindav1beta1.DbUser, dbcr *kindav1beta1.Database) error {
	finalizer := dbUserFinalizer(dbusercr)
	if !controllerutil.ContainsFinalizer(dbusercr, finalizer) {
		return nil
	}

	userSecret, err := r.getDbUserSecret(ctx, dbusercr)
	if k8serrors.IsNotFound(err) {
		userSecret = nil
	} else if err != nil {
		return err
	}

	creds, err := dbUserDeleteCredentials(dbusercr, dbcr, userSecret)
	if err != nil {
		return err
	}

	instance := &kindav1.DbInstance{}
	if err := r.Get(ctx, types.NamespacedName{Name: dbcr.Spec.Instance}, instance); err != nil {
		return err
	}
	db, dbuser, err := dbhelper.FetchDatabaseData(ctx, dbcr, creds, instance)
	if err != nil {
		return err
	}
	existingUser := configureDbUser(ctx, dbusercr, dbuser, creds)

	adminCred, err := r.getAdminCredentials(ctx, instance)
	if err != nil {
		return err
	}

	if userSecret != nil {
		if err := r.handleTemplatedCredentials(ctx, dbcr, dbusercr, dbuser); client.IgnoreNotFound(err) != nil {
			return err
		}
	}

	if existingUser {
		if err := database.RevokePermissions(ctx, db, dbuser, adminCred); err != nil {
			return err
		}
		r.Recorder.Eventf(dbusercr, nil, corev1.EventTypeNormal, "PermissionsRevoked", "DeleteUser", "Revoked permissions from the existing user %s", dbuser.Username)
	} else {
		if err := database.DeleteUser(ctx, db, dbuser, adminCred); err != nil {
			return err
		}
		r.Recorder.Eventf(dbusercr, nil, corev1.EventTypeNormal, "UserDeleted", "DeleteUser", "Deleted the user %s", dbuser.Username)
	}

	if userSecret != nil {
		if err := helpers.ReleaseOwned(ctx, r.Client, dbusercr, userSecret); client.IgnoreNotFound(err) != nil {
			return err
		}
	}

	if err := r.removeFinalizer(ctx, dbcr, finalizer); err != nil {
		return err
	}
	return r.removeFinalizer(ctx, dbusercr, finalizer)
}

func dbUserFinalizer(dbusercr *kindav1beta1.DbUser) string {
	return "dbuser." + dbusercr.Name
}

// Metadata is patched on a copy, so the response doesn't overwrite the status
// that is being built in memory during the reconciliation.

func (r *DbUserReconciler) addFinalizer(ctx context.Context, obj client.Object, finalizer string) error {
	if controllerutil.ContainsFinalizer(obj, finalizer) {
		return nil
	}
	updated := obj.DeepCopyObject().(client.Object)
	controllerutil.AddFinalizer(updated, finalizer)
	return r.Patch(ctx, updated, client.MergeFromWithOptions(obj, client.MergeFromWithOptimisticLock{}))
}

func (r *DbUserReconciler) removeFinalizer(ctx context.Context, obj client.Object, finalizer string) error {
	if !controllerutil.ContainsFinalizer(obj, finalizer) {
		return nil
	}
	updated := obj.DeepCopyObject().(client.Object)
	controllerutil.RemoveFinalizer(updated, finalizer)
	return r.Patch(ctx, updated, client.MergeFromWithOptions(obj, client.MergeFromWithOptimisticLock{}))
}

func (r *DbUserReconciler) removeAnnotation(ctx context.Context, obj client.Object, key string) error {
	updated := obj.DeepCopyObject().(client.Object)
	annotations := maps.Clone(updated.GetAnnotations())
	delete(annotations, key)
	updated.SetAnnotations(annotations)
	return r.Patch(ctx, updated, client.MergeFrom(obj))
}

func (r *DbUserReconciler) setConditionTrue(dbusercr *kindav1beta1.DbUser, conditionType, reason, message string) {
	meta.SetStatusCondition(&dbusercr.Status.Conditions, metav1.Condition{
		Type:               conditionType,
		Status:             metav1.ConditionTrue,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: dbusercr.Generation,
	})
}

// setConditionFalse emits a warning only when the condition becomes false,
// so a failure that is retried doesn't produce an event on every attempt.
func (r *DbUserReconciler) setConditionFalse(dbusercr *kindav1beta1.DbUser, conditionType, reason string, err error) {
	if !meta.IsStatusConditionFalse(dbusercr.Status.Conditions, conditionType) {
		r.Recorder.Eventf(dbusercr, nil, corev1.EventTypeWarning, reason, "Reconcile", "%s", err.Error())
	}
	meta.SetStatusCondition(&dbusercr.Status.Conditions, metav1.Condition{
		Type:               conditionType,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            err.Error(),
		ObservedGeneration: dbusercr.Generation,
	})
}

func dbUserDeleteCredentials(dbusercr *kindav1beta1.DbUser, dbcr *kindav1beta1.Database, userSecret *corev1.Secret) (database.Credentials, error) {
	creds := database.Credentials{
		Name:     dbcr.Status.DatabaseName,
		Username: dbusercr.Status.UserName,
	}
	if userSecret != nil && (creds.Name == "" || creds.Username == "") {
		secretCreds, err := parseDbUserSecretData(dbcr.Status.Engine, userSecret.Data)
		if err != nil {
			return creds, err
		}
		if creds.Name == "" {
			creds.Name = secretCreds.Name
		}
		if creds.Username == "" {
			creds.Username = secretCreds.Username
		}
	}
	if creds.Username == "" {
		username, err := dbhelper.GenerateDatabaseUsername(dbusercr.ObjectMeta, dbcr.Status.Engine, dbusercr.Spec.ExistingUser)
		if err != nil {
			return creds, err
		}
		creds.Username = username
	}
	if creds.Name == "" {
		return creds, errors.New("database name is not recorded in status")
	}

	return creds, nil
}

func configureDbUser(ctx context.Context, dbusercr *kindav1beta1.DbUser, dbuser *database.DatabaseUser, creds database.Credentials) bool {
	log := log.FromContext(ctx)
	if val, ok := dbusercr.Annotations[consts.GRANT_TO_ADMIN_ON_DELETE]; ok {
		boolVal, err := strconv.ParseBool(val)
		if err != nil {
			log.Info("can't parse a value of an annotation into a bool, ignoring", "annotation", consts.GRANT_TO_ADMIN_ON_DELETE, "value", val, "error", err)
		} else {
			dbuser.GrantToAdminOnDelete = boolVal
		}
	}

	dbuser.ExtraPrivileges = dbusercr.Spec.ExtraPrivileges
	dbuser.GrantToAdmin = dbusercr.Spec.GrantToAdmin
	dbuser.AccessType = dbusercr.Spec.AccessType
	dbuser.Password = creds.Password
	dbuser.Username = creds.Username

	existingUser := false
	// TODO: Remove this annotation
	if allowExistingRaw, ok := dbusercr.Annotations[consts.ALLOW_EXISTING_USER]; ok {
		log.Info("Annotation is deprecated, please use .spec.existingUser instead", "annotation", consts.ALLOW_EXISTING_USER)
		boolVal, err := strconv.ParseBool(allowExistingRaw)
		if err != nil {
			log.Info("can't parse a value of an annotation into a bool, ignoring", "annotation", consts.ALLOW_EXISTING_USER, "value", allowExistingRaw, "error", err)
		} else {
			existingUser = boolVal
		}
	}
	if len(dbusercr.Spec.ExistingUser) > 0 {
		existingUser = true
	}

	return existingUser
}

func (r *DbUserReconciler) getDbUserSecret(ctx context.Context, dbucr *kindav1beta1.DbUser) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{
		Namespace: dbucr.Namespace,
		Name:      dbucr.Spec.SecretName,
	}
	err := r.Get(ctx, key, secret)
	if err != nil {
		return nil, err
	}

	return secret, nil
}

func parseDbUserSecretData(engine string, data map[string][]byte) (database.Credentials, error) {
	cred := database.Credentials{}

	switch engine {
	case "postgres":
		if name, ok := data["POSTGRES_DB"]; ok {
			cred.Name = string(name)
		} else {
			return cred, errors.New("POSTGRES_DB key does not exist in secret data")
		}

		if user, ok := data["POSTGRES_USER"]; ok {
			cred.Username = string(user)
		} else {
			return cred, errors.New("POSTGRES_USER key does not exist in secret data")
		}

		if pass, ok := data["POSTGRES_PASSWORD"]; ok {
			cred.Password = string(pass)
		} else {
			return cred, errors.New("POSTGRES_PASSWORD key does not exist in secret data")
		}

		return cred, nil
	case "mysql":
		if name, ok := data["DB"]; ok {
			cred.Name = string(name)
		} else {
			return cred, errors.New("DB key does not exist in secret data")
		}

		if user, ok := data["USER"]; ok {
			cred.Username = string(user)
		} else {
			return cred, errors.New("USER key does not exist in secret data")
		}

		if pass, ok := data["PASSWORD"]; ok {
			cred.Password = string(pass)
		} else {
			return cred, errors.New("PASSWORD key does not exist in secret data")
		}

		return cred, nil
	case "clickhouse":
		if name, ok := data["CLICKHOUSE_DB"]; ok {
			cred.Name = string(name)
		} else {
			return cred, errors.New("CLICKHOUSE_DB key does not exist in secret data")
		}

		if user, ok := data["CLICKHOUSE_USER"]; ok {
			cred.Username = string(user)
		} else {
			return cred, errors.New("CLICKHOUSE_USER key does not exist in secret data")
		}

		if pass, ok := data["CLICKHOUSE_PASSWORD"]; ok {
			cred.Password = string(pass)
		} else {
			return cred, errors.New("CLICKHOUSE_PASSWORD key does not exist in secret data")
		}

		return cred, nil
	default:
		return cred, errors.New("not supported engine type")
	}
}

func (r *DbUserReconciler) getAdminCredentials(ctx context.Context, instance *kindav1.DbInstance) (*database.DatabaseUser, error) {
	username, err := helpers.GetValueFromSource(ctx, r.Client, instance.Spec.Auth.Username)
	if err != nil {
		return nil, err
	}
	password, err := helpers.GetValueFromSource(ctx, r.Client, instance.Spec.Auth.Password)
	if err != nil {
		return nil, err
	}

	return &database.DatabaseUser{
		Username: username,
		Password: password,
	}, nil
}

// If dbuser has a deletion timestamp, this function will remove all the templated fields from
// secrets and configmaps, so it's a generic function that can be used for both:
// creating and removing
// It's mostly a copy-paste from the database controller, maybe it might be refactored
func (r *DbUserReconciler) handleTemplatedCredentials(ctx context.Context, dbcr *kindav1beta1.Database, dbusercr *kindav1beta1.DbUser, dbuser *database.DatabaseUser) error {
	databaseSecret, err := r.getDbUserSecret(ctx, dbusercr)
	if err != nil {
		return err
	}

	databaseConfigMap, err := r.getDatabaseConfigMap(ctx, dbcr)
	if err != nil {
		return err
	}

	creds, err := dbhelper.ParseDatabaseSecretData(dbcr, databaseSecret.Data)
	if err != nil {
		return err
	}

	// We don't need dbuser here, because if it's not nil, templates will be built for the dbuser, not the database
	instance := &kindav1.DbInstance{}
	if err := r.Get(ctx, types.NamespacedName{Name: dbcr.Spec.Instance}, instance); err != nil {
		return err
	}

	db, _, err := dbhelper.FetchDatabaseData(ctx, dbcr, creds, instance)
	if err != nil {
		return err
	}

	templateds, err := templates.NewTemplateDataSource(dbcr, dbusercr, databaseSecret, databaseConfigMap, db, dbuser, instance.Spec.InstanceVars)
	if err != nil {
		return err
	}

	if !dbusercr.IsDeleted() {
		if err := templateds.Render(dbusercr.Spec.Credentials.Templates); err != nil {
			return err
		}
	} else {
		// Render with an empty slice, so templated entries are removed from Data and Annotations
		if err := templateds.Render(kindav1beta1.Templates{}); err != nil {
			return err
		}
	}

	if _, err := r.applyDbUserSecret(ctx, dbusercr, templateds.SecretK8sObj); err != nil {
		return err
	}

	// Set it to nil explicitly to ensure it's picked up by the GC
	templateds = nil

	return nil
}

func (r *DbUserReconciler) getDatabaseConfigMap(ctx context.Context, dbcr *kindav1beta1.Database) (*corev1.ConfigMap, error) {
	configMap := &corev1.ConfigMap{}
	key := types.NamespacedName{
		Namespace: dbcr.Namespace,
		Name:      dbcr.Spec.SecretName,
	}
	err := r.Get(ctx, key, configMap)
	if err != nil {
		return nil, err
	}

	return configMap, nil
}
