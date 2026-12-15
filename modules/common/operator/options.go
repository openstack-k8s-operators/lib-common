/*
Copyright 2025 Red Hat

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

// Package operator provides configuration options and utilities for Kubernetes operators
package operator

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
)

const (
	// AllowedNamespacesEnvVar - name of the environment variable holding a comma
	// separated list of the namespaces an OpenStack deployment occupies. An
	// unset or empty value means no restriction is configured.
	//
	// This is the one generic statement of "the namespaces this deployment is
	// about", set once on every operator deployment rather than per operator.
	// SetManagerOptions turns it into the manager cache scope, so the operator
	// only watches and reconciles there. An operator with a further namespace
	// scoped policy of its own, for example deciding which custom resources may
	// drive a privileged cluster write, should read the same list through
	// GetAllowedNamespaces instead of introducing a variable of its own.
	//
	// What an unset value means is each consumer's choice. The cache stays
	// cluster scoped, which is the backwards compatible default, while a
	// consumer guarding a privileged write is free to fall back to something
	// closed instead.
	AllowedNamespacesEnvVar = "OPENSTACK_ALLOWED_NAMESPACES"

	// CacheExtraNamespacesEnvVar - name of the environment variable holding a
	// comma separated list of additional namespaces to keep in the manager
	// cache, on top of AllowedNamespacesEnvVar.
	//
	// This is the deployment time escape hatch, for a namespace that only the
	// administrator can know. An operator that always needs a namespace should
	// declare it in its own main through WithCacheExtraNamespaces rather than
	// rely on something else to set this.
	//
	// It only widens the cache, and is deliberately not part of
	// GetAllowedNamespaces: a consumer using the allowed namespaces as policy
	// input must not read "the operator can look here" as "this namespace is
	// part of the deployment".
	//
	// Ignored when AllowedNamespacesEnvVar is unset, as the cache is then
	// already cluster scoped.
	CacheExtraNamespacesEnvVar = "OPENSTACK_CACHE_EXTRA_NAMESPACES"

	// OperatorNamespaceEnvVar - name of the environment variable holding the
	// namespace the operator pod itself runs in, usually injected via the
	// downward API.
	OperatorNamespaceEnvVar = "OPERATOR_NAMESPACE"

	// PodNamespaceEnvVar - alternative name of the environment variable holding
	// the namespace the operator pod itself runs in.
	PodNamespaceEnvVar = "POD_NAMESPACE"

	// serviceAccountNamespaceFile - in cluster location of the namespace of the
	// pod, used as a fallback when neither OperatorNamespaceEnvVar nor
	// PodNamespaceEnvVar are set.
	serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

// ErrInvalidNamespace - an entry of a namespace list environment variable is
// not a valid namespace name.
var ErrInvalidNamespace = errors.New("invalid namespace")

// ErrUnknownOperatorNamespace - the namespace the operator pod itself runs in
// could not be determined, so it can not be added to a restricted manager
// cache. Logged rather than returned, so an operator run out of cluster still
// starts, but every cached read against the namespace of the operator fails
// while this holds.
var ErrUnknownOperatorNamespace = errors.New("unable to determine the namespace the operator runs in")

// GetAllowedNamespaces - returns the namespaces the OpenStack deployment
// occupies, as configured via the OPENSTACK_ALLOWED_NAMESPACES environment
// variable. Entries are trimmed, validated and deduplicated, and the returned
// order is stable.
//
// An empty result means no restriction is configured. It is up to the caller
// whether that means "everywhere" or a closed default of its own.
//
// The result deliberately excludes OPENSTACK_CACHE_EXTRA_NAMESPACES, so it is
// safe to use as policy input and not only as cache configuration.
func GetAllowedNamespaces() ([]string, error) {
	return parseNamespaceList(AllowedNamespacesEnvVar)
}

// parseNamespaceList - read a comma separated namespace list from envName,
// validate every entry as a DNS1123 label and drop empty entries and
// duplicates.
func parseNamespaceList(envName string) ([]string, error) {
	namespaces := []string{}

	for _, entry := range strings.Split(os.Getenv(envName), ",") {
		ns := strings.TrimSpace(entry)
		if ns == "" {
			continue
		}
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return nil, fmt.Errorf("%w %q in '%s': %s",
				ErrInvalidNamespace, ns, envName, strings.Join(errs, ", "))
		}
		if !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
	}

	return namespaces, nil
}

// GetOperatorNamespace - returns the namespace the operator pod itself runs in.
// It prefers OPERATOR_NAMESPACE, then POD_NAMESPACE and finally falls back to
// the namespace exposed in the service account token volume. An empty string is
// returned when the namespace can not be determined, e.g. when running outside
// of a cluster.
func GetOperatorNamespace() string {
	for _, envVar := range []string{OperatorNamespaceEnvVar, PodNamespaceEnvVar} {
		if ns := strings.TrimSpace(os.Getenv(envVar)); ns != "" {
			return ns
		}
	}

	if data, err := os.ReadFile(serviceAccountNamespaceFile); err == nil {
		return strings.TrimSpace(string(data))
	}

	return ""
}

// ManagerOption customizes SetManagerOptions.
type ManagerOption func(*managerConfig)

type managerConfig struct {
	cacheExtraNamespaces []string
}

// WithCacheExtraNamespaces - namespaces this operator always has to keep in its
// manager cache on top of the allowed namespaces, because it reads resources
// there that are not part of the OpenStack deployment.
//
// Declare them here, in the main of the operator that needs them, rather than
// expect whoever renders the deployment to know. The operator is the only place
// that knows which cluster resources it reads, and getting the list wrong does
// not degrade it: controller-runtime turns a read outside the cached namespaces
// into an error rather than a NotFound, so a graceful degradation path written
// around NotFound does not run.
//
// Merged with CacheExtraNamespacesEnvVar, and like it ignored when the operator
// is cluster scoped and excluded from GetAllowedNamespaces.
func WithCacheExtraNamespaces(namespaces ...string) ManagerOption {
	return func(cfg *managerConfig) {
		cfg.cacheExtraNamespaces = append(cfg.cacheExtraNamespaces, namespaces...)
	}
}

// SetManagerOptions - Get options from environment, validate and set controller manager options.
func SetManagerOptions(options *ctrl.Options, setupLog logr.Logger, opts ...ManagerOption) error {
	cfg := &managerConfig{}
	for _, opt := range opts {
		opt(cfg)
	}

	leaseDuration, err := getEnvInDuration("LEASE_DURATION")
	if err != nil {
		return err
	} else if leaseDuration != 0 {
		setupLog.Info("manager configured with lease duration", "seconds", int(leaseDuration.Seconds()))
		options.LeaseDuration = &leaseDuration
	}

	renewDeadline, err := getEnvInDuration("RENEW_DEADLINE")
	if err != nil {
		return err
	} else if renewDeadline != 0 {
		setupLog.Info("manager configured with renew deadline", "seconds", int(renewDeadline.Seconds()))
		options.RenewDeadline = &renewDeadline
	}

	retryPeriod, err := getEnvInDuration("RETRY_PERIOD")
	if err != nil {
		return err
	} else if retryPeriod != 0 {
		setupLog.Info("manager configured with retry period", "seconds", int(retryPeriod.Seconds()))
		options.RetryPeriod = &retryPeriod
	}

	if err := setCacheNamespaces(options, setupLog, cfg.cacheExtraNamespaces); err != nil {
		return err
	}

	return nil
}

// setCacheNamespaces - restrict the manager cache, and with it every watch and
// every cached read of the controllers using it, to the namespaces listed in
// OPENSTACK_ALLOWED_NAMESPACES.
//
// The cache additionally covers the namespaces declared through
// WithCacheExtraNamespaces and listed in OPENSTACK_CACHE_EXTRA_NAMESPACES, for
// resources the operator reads outside the OpenStack deployment.
//
// Cluster scoped objects stay cached cluster wide, controller-runtime keeps
// those in a separate global cache.
//
// Cache.ByObject entries follow along without needing to be touched here.
// controller-runtime copies Cache.DefaultNamespaces into the Namespaces of a
// ByObject entry for a namespaced kind that left it nil, and rejects a ByObject
// entry for a cluster scoped kind that sets Namespaces at all, so the only way
// an entry escapes the restriction is a caller setting Namespaces to an empty
// but non nil map, which is the documented way of asking for all namespaces for
// that one kind. That is an explicit choice rather than an oversight, so it is
// left alone, but it is logged, as it is the one scope this function configures
// that the resulting manager does not honour.
//
// A cache.Config a caller already put in Cache.DefaultNamespaces is kept, so a
// per namespace config can be set up before calling. Note that such an entry
// restricts the cache on its own, including when OPENSTACK_ALLOWED_NAMESPACES
// is unset, which is why additional namespaces belong in
// WithCacheExtraNamespaces and not in a pre-populated map.
//
// The namespace the operator itself runs in is added to the set whenever it can
// be determined. Operators read and write their own resources there, e.g. RBAC,
// config maps and secrets owned by the operator deployment, and a cached read
// against a namespace outside the cache fails rather than returning NotFound.
// When none of OPERATOR_NAMESPACE, POD_NAMESPACE or the service account
// namespace file yield it, the deployment is misconfigured for a namespace
// scoped cache and that is logged as an error, loudly rather than fatally so an
// operator run out of cluster still starts.
func setCacheNamespaces(options *ctrl.Options, setupLog logr.Logger, declaredExtraNamespaces []string) error {
	allowedNamespaces, err := GetAllowedNamespaces()
	if err != nil {
		return err
	}

	if len(allowedNamespaces) == 0 {
		// Nothing to widen, the cache is not restricted by this package. A
		// caller that populated the map itself still gets what it asked for,
		// but say so rather than let it look like a cluster scoped manager.
		if len(options.Cache.DefaultNamespaces) > 0 {
			setupLog.Info("manager restricted to caller configured namespaces",
				"reason", fmt.Sprintf("'%s' not set", AllowedNamespacesEnvVar),
				"namespaces", slices.Sorted(maps.Keys(options.Cache.DefaultNamespaces)))
			logClusterWideByObject(options, setupLog)
			return nil
		}

		setupLog.Info("manager watching all namespaces",
			"reason", fmt.Sprintf("'%s' not set", AllowedNamespacesEnvVar))
		return nil
	}

	envExtraNamespaces, err := parseNamespaceList(CacheExtraNamespacesEnvVar)
	if err != nil {
		return err
	}

	namespaces := slices.Clone(allowedNamespaces)
	extras := append(slices.Clone(declaredExtraNamespaces), envExtraNamespaces...)
	if operatorNamespace := GetOperatorNamespace(); operatorNamespace != "" {
		extras = append(extras, operatorNamespace)
	} else {
		// Not fatal, an operator run out of cluster has no namespace of its
		// own, but in cluster this means every cached read of a resource the
		// operator owns fails with "unknown namespace for the cache". Say so
		// here rather than let it be learnt from that error.
		setupLog.Error(ErrUnknownOperatorNamespace,
			"manager cache does not cover the namespace of the operator itself",
			"tried", []string{OperatorNamespaceEnvVar, PodNamespaceEnvVar, serviceAccountNamespaceFile},
			"consequence", "cached reads against that namespace fail instead of returning NotFound",
			"fix", fmt.Sprintf("set '%s' on the operator deployment via the downward API, "+
				"or list the namespace in '%s'", OperatorNamespaceEnvVar, CacheExtraNamespacesEnvVar))
	}
	for _, ns := range extras {
		ns = strings.TrimSpace(ns)
		if ns == "" {
			continue
		}
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return fmt.Errorf("%w %q for the manager cache: %s",
				ErrInvalidNamespace, ns, strings.Join(errs, ", "))
		}
		if !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
	}

	if options.Cache.DefaultNamespaces == nil {
		options.Cache.DefaultNamespaces = map[string]cache.Config{}
	}
	for _, ns := range namespaces {
		if _, ok := options.Cache.DefaultNamespaces[ns]; !ok {
			options.Cache.DefaultNamespaces[ns] = cache.Config{}
		}
	}

	setupLog.Info("manager restricted to namespaces", "namespaces", namespaces)
	logClusterWideByObject(options, setupLog)

	return nil
}

// logClusterWideByObject - report the Cache.ByObject entries that opted out of
// the namespace restriction.
//
// A nil Namespaces on an entry for a namespaced kind is filled in from
// Cache.DefaultNamespaces by controller-runtime, and an entry for a cluster
// scoped kind must leave it nil, so those need nothing from us. An empty but
// non nil Namespaces is the documented way of asking for all namespaces for
// that one kind, which is the caller's to make, but it should not be a silent
// hole in a cache this function has just restricted.
func logClusterWideByObject(options *ctrl.Options, setupLog logr.Logger) {
	clusterWide := []string{}
	for obj, byObject := range options.Cache.ByObject {
		if byObject.Namespaces != nil && len(byObject.Namespaces) == 0 {
			clusterWide = append(clusterWide, fmt.Sprintf("%T", obj))
		}
	}
	if len(clusterWide) == 0 {
		return
	}
	slices.Sort(clusterWide)

	setupLog.Info("manager cache stays cluster wide for some types",
		"reason", "'Cache.ByObject' entries with an empty 'Namespaces' ask for all namespaces for that kind",
		"types", clusterWide,
		"fix", "leave 'Namespaces' nil on the entry to inherit the restricted namespaces")
}

func getEnvInDuration(envName string) (time.Duration, error) {
	var durationInt int64
	if durationStr := os.Getenv(envName); durationStr != "" {
		var err error
		if durationInt, err = strconv.ParseInt(durationStr, 10, 64); err != nil {
			return 0, fmt.Errorf("unable to parse provided '%s', err: '%w'", envName, err)
		}
	}
	return time.Duration(durationInt) * time.Second, nil
}
