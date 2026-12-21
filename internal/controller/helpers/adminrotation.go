package helpers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	kindav1 "github.com/db-operator/db-operator/v2/api/v1"
	"github.com/db-operator/db-operator/v2/pkg/consts"
	"github.com/db-operator/db-operator/v2/pkg/utils/database"
	"github.com/db-operator/db-operator/v2/pkg/utils/kci"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	AdminSecretUsernameKey = "username"
	AdminSecretPasswordKey = "password"
	// Holds the new password between writing it and applying it to the server,
	// so that a crash in between can't lose it.
	AdminSecretPendingKey        = "pending-password"
	AdminSecretRotatedAnnotation = "kinda.rocks/last-rotation"

	DefaultRotationInterval = 720 * time.Hour

	serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

// AdminRotator is the part of a database that rotation needs.
type AdminRotator interface {
	CheckStatus(ctx context.Context, user *database.DatabaseUser) error
	UpdateAdminPassword(ctx context.Context, admin *database.DatabaseUser, newPassword string) error
}

// RotationEnabled tells if the operator manages the admin password of the instance.
func RotationEnabled(dbin *kindav1.DbInstance) bool {
	return dbin.Spec.Auth != nil && dbin.Spec.Auth.Rotation != nil && dbin.Spec.Auth.Rotation.Enabled
}

// ManagedSecretRef is where the credentials managed by the operator are stored.
func ManagedSecretRef(dbin *kindav1.DbInstance) (types.NamespacedName, error) {
	ref := types.NamespacedName{Name: dbin.Name + "-admin"}
	if s := dbin.Spec.Auth.Rotation.Secret; s != nil {
		if s.Name != "" {
			ref.Name = s.Name
		}
		ref.Namespace = s.Namespace
	}
	if ref.Namespace == "" {
		raw, err := os.ReadFile(serviceAccountNamespaceFile)
		if err != nil {
			return ref, errors.New("can't find the operator namespace, set auth.rotation.secret.namespace")
		}
		ref.Namespace = strings.TrimSpace(string(raw))
	}
	return ref, nil
}

// AdminCredentials returns the credentials to log in to the instance with. With rotation
// enabled those are the managed ones, and the configured ones only until they exist.
func AdminCredentials(ctx context.Context, c client.Client, dbin *kindav1.DbInstance) (*database.DatabaseUser, error) {
	if RotationEnabled(dbin) {
		ref, err := ManagedSecretRef(dbin)
		if err != nil {
			return nil, err
		}
		secret := &corev1.Secret{}
		err = c.Get(ctx, ref, secret)
		if err == nil {
			return userFromSecret(secret), nil
		}
		if !k8serrors.IsNotFound(err) {
			return nil, err
		}
	}
	return configuredCredentials(ctx, c, dbin)
}

func configuredCredentials(ctx context.Context, c client.Client, dbin *kindav1.DbInstance) (*database.DatabaseUser, error) {
	username, err := GetValueFromSource(ctx, c, dbin.Spec.Auth.Username)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch username from source: %w", err)
	}
	password, err := GetValueFromSource(ctx, c, dbin.Spec.Auth.Password)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch password from source: %w", err)
	}
	return &database.DatabaseUser{Username: username, Password: password}, nil
}

func userFromSecret(secret *corev1.Secret) *database.DatabaseUser {
	return &database.DatabaseUser{
		Username: string(secret.Data[AdminSecretUsernameKey]),
		Password: string(secret.Data[AdminSecretPasswordKey]),
	}
}

// RotationResult says what the credentials are after a reconcile.
type RotationResult struct {
	Admin        *database.DatabaseUser
	SecretRef    types.NamespacedName
	LastRotation time.Time
	// When the next rotation is due.
	NextRotation time.Time
}

// ReconcileAdminCredentials creates the managed secret from the configured credentials if it
// is missing, finishes an interrupted rotation, and rotates the password when it is due.
func ReconcileAdminCredentials(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	dbin *kindav1.DbInstance,
	db AdminRotator,
	now time.Time,
) (*RotationResult, error) {
	ref, err := ManagedSecretRef(dbin)
	if err != nil {
		return nil, err
	}
	secret, err := getOrCreateManagedSecret(ctx, c, scheme, dbin, ref)
	if err != nil {
		return nil, err
	}
	admin := userFromSecret(secret)

	if pending := string(secret.Data[AdminSecretPendingKey]); pending != "" {
		if admin, err = finishRotation(ctx, c, secret, db, admin, pending, now); err != nil {
			return nil, err
		}
	}

	interval := dbin.Spec.Auth.Rotation.Interval.Duration
	if interval <= 0 {
		interval = DefaultRotationInterval
	}
	last := lastRotation(secret)
	if last.IsZero() || !now.Before(last.Add(interval)) {
		if admin, err = rotate(ctx, c, secret, db, admin, now); err != nil {
			return nil, err
		}
		last = now
	}
	return &RotationResult{Admin: admin, SecretRef: ref, LastRotation: last, NextRotation: last.Add(interval)}, nil
}

func getOrCreateManagedSecret(ctx context.Context, c client.Client, scheme *runtime.Scheme, dbin *kindav1.DbInstance, ref types.NamespacedName) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	err := c.Get(ctx, ref, secret)
	if err == nil {
		return secret, nil
	}
	if !k8serrors.IsNotFound(err) {
		return nil, err
	}
	initial, err := configuredCredentials(ctx, c, dbin)
	if err != nil {
		return nil, err
	}
	secret = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ref.Name,
			Namespace: ref.Namespace,
			Labels:    map[string]string{consts.DBINSTANCE_NAME_LABEL_KEY: dbin.Name},
		},
		Data: map[string][]byte{
			AdminSecretUsernameKey: []byte(initial.Username),
			AdminSecretPasswordKey: []byte(initial.Password),
		},
	}
	if err := controllerutil.SetControllerReference(dbin, secret, scheme); err != nil {
		return nil, err
	}
	if err := c.Create(ctx, secret); err != nil {
		return nil, err
	}
	return secret, nil
}

// finishRotation completes a rotation that was interrupted after the new password was stored.
func finishRotation(
	ctx context.Context,
	c client.Client,
	secret *corev1.Secret,
	db AdminRotator,
	admin *database.DatabaseUser,
	pending string,
	now time.Time,
) (*database.DatabaseUser, error) {
	next := &database.DatabaseUser{Username: admin.Username, Password: pending}
	if err := db.CheckStatus(ctx, next); err != nil {
		// The server doesn't know the new password yet.
		if err := db.CheckStatus(ctx, admin); err != nil {
			return nil, fmt.Errorf("neither the current nor the pending admin password work: %w", err)
		}
		if err := db.UpdateAdminPassword(ctx, admin, pending); err != nil {
			return nil, fmt.Errorf("failed to set the pending admin password: %w", err)
		}
	}
	return next, promote(ctx, c, secret, pending, now)
}

// rotate stores a new password, applies it to the server, and makes it the current one.
func rotate(ctx context.Context, c client.Client, secret *corev1.Secret, db AdminRotator, admin *database.DatabaseUser, now time.Time) (*database.DatabaseUser, error) {
	newPassword, err := kci.GeneratePass()
	if err != nil {
		return nil, err
	}
	secret.Data[AdminSecretPendingKey] = []byte(newPassword)
	if err := c.Update(ctx, secret); err != nil {
		return nil, err
	}
	if err := db.UpdateAdminPassword(ctx, admin, newPassword); err != nil {
		return nil, fmt.Errorf("failed to rotate the admin password: %w", err)
	}
	next := &database.DatabaseUser{Username: admin.Username, Password: newPassword}
	return next, promote(ctx, c, secret, newPassword, now)
}

func promote(ctx context.Context, c client.Client, secret *corev1.Secret, password string, now time.Time) error {
	secret.Data[AdminSecretPasswordKey] = []byte(password)
	delete(secret.Data, AdminSecretPendingKey)
	if secret.Annotations == nil {
		secret.Annotations = map[string]string{}
	}
	secret.Annotations[AdminSecretRotatedAnnotation] = now.UTC().Format(time.RFC3339)
	return c.Update(ctx, secret)
}

func lastRotation(secret *corev1.Secret) time.Time {
	t, err := time.Parse(time.RFC3339, secret.Annotations[AdminSecretRotatedAnnotation])
	if err != nil {
		return time.Time{}
	}
	return t
}
