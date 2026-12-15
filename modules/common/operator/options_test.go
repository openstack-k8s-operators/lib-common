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

package operator

import (
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestGetEnvInDuration(t *testing.T) {
	tests := []struct {
		name     string
		envName  string
		envValue string
		wantErr  bool
		expect   time.Duration
	}{
		{
			name:     "Test valid",
			envName:  "VALID",
			envValue: "30",
			wantErr:  false,
			expect:   time.Duration(30 * time.Second),
		},
		{
			name:     "Test invvalid",
			envName:  "INVALID",
			envValue: "3x0",
			wantErr:  true,
			expect:   time.Duration(60 * time.Second),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.envName, tt.envValue)
			res, err := getEnvInDuration(tt.envName)
			if tt.wantErr {
				if err == nil {
					t.Errorf("getEnvInDuration() expected error but got none")
				}
				return
			} else if err != nil {
				t.Errorf("getEnvInDuration() unexpected error: %v", err)
				return
			}
			if res != tt.expect {
				t.Errorf("getEnvInDuration() got = %v, want %v", res, tt.expect)
			}
		})
	}
}

func TestSetManagerOptions(t *testing.T) {
	var durationInt int64
	var expectedValue time.Duration
	setupLog := logr.New(nil)

	tests := []struct {
		name          string
		leaseDuration string
		renewDeadline string
		retryPeriod   string
		wantErr       bool
	}{
		{
			name:          "Test SetOperatorOptions valid values",
			leaseDuration: "137",
			renewDeadline: "107",
			retryPeriod:   "26",
			wantErr:       false,
		},
		{
			name:          "Test SetOperatorOptions invalid values",
			leaseDuration: "foo",
			renewDeadline: "bar",
			retryPeriod:   "INVALID",
			wantErr:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LEASE_DURATION", tt.leaseDuration)
			t.Setenv("RENEW_DEADLINE", tt.renewDeadline)
			t.Setenv("RETRY_PERIOD", tt.retryPeriod)
			options := ctrl.Options{}
			err := SetManagerOptions(&options, setupLog)
			if tt.wantErr {
				if err == nil {
					t.Errorf("SetOperatorOptions() expected error but got none")
				}
				return
			} else if err != nil {
				t.Errorf("SetOperatorOptions() unexpected error: %v", err)
				return
			}

			durationInt, _ = strconv.ParseInt(tt.leaseDuration, 10, 64)
			expectedValue = time.Duration(durationInt) * time.Second
			if *options.LeaseDuration != expectedValue {
				t.Errorf("SetOperatorOptions() got = %v, want %v", options.LeaseDuration, expectedValue)
			}

			durationInt, _ = strconv.ParseInt(tt.renewDeadline, 10, 64)
			expectedValue = time.Duration(durationInt) * time.Second
			if *options.RenewDeadline != expectedValue {
				t.Errorf("SetOperatorOptions() got = %v, want %v", options.RenewDeadline, expectedValue)
			}

			durationInt, _ = strconv.ParseInt(tt.retryPeriod, 10, 64)
			expectedValue = time.Duration(durationInt) * time.Second
			if *options.RetryPeriod != expectedValue {
				t.Errorf("SetOperatorOptions() got = %v, want %v", options.RetryPeriod, expectedValue)
			}
		})
	}
}

func TestGetAllowedNamespaces(t *testing.T) {
	tests := []struct {
		name     string
		envValue string
		wantErr  bool
		expect   []string
	}{
		{
			name:     "unset keeps the operator cluster scoped",
			envValue: "",
			expect:   []string{},
		},
		{
			name:     "only separators keeps the operator cluster scoped",
			envValue: " , ,,",
			expect:   []string{},
		},
		{
			name:     "single namespace",
			envValue: "openstack",
			expect:   []string{"openstack"},
		},
		{
			name:     "multiple namespaces keep their order and get trimmed",
			envValue: " openstack , openstack-b ,openstack-c",
			expect:   []string{"openstack", "openstack-b", "openstack-c"},
		},
		{
			name:     "duplicates are collapsed",
			envValue: "openstack,openstack-b,openstack",
			expect:   []string{"openstack", "openstack-b"},
		},
		{
			name:     "invalid namespace name is rejected",
			envValue: "openstack,Not_A_Namespace",
			wantErr:  true,
		},
		{
			name:     "namespace name too long is rejected",
			envValue: "aaaaaaaaaabbbbbbbbbbccccccccccddddddddddeeeeeeeeeeffffffffffgggg",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(AllowedNamespacesEnvVar, tt.envValue)

			res, err := GetAllowedNamespaces()
			if tt.wantErr {
				if err == nil {
					t.Errorf("GetAllowedNamespaces() expected error but got none")
				}
				return
			} else if err != nil {
				t.Errorf("GetAllowedNamespaces() unexpected error: %v", err)
				return
			}

			if !slices.Equal(res, tt.expect) {
				t.Errorf("GetAllowedNamespaces() got = %v, want %v", res, tt.expect)
			}
		})
	}
}

func TestSetManagerOptionsCacheNamespaces(t *testing.T) {
	setupLog := logr.New(nil)

	tests := []struct {
		name              string
		allowedNamespaces string
		extraNamespaces   string
		declaredExtras    []string
		operatorNamespace string
		preConfigured     map[string]cache.Config
		wantErr           bool
		expect            []string
	}{
		{
			name:              "unset leaves the cache cluster scoped",
			allowedNamespaces: "",
			operatorNamespace: "openstack-operators",
			expect:            nil,
		},
		{
			name:              "extra namespaces widen the cache",
			allowedNamespaces: "openstack",
			extraNamespaces:   "openshift-machine-api",
			operatorNamespace: "openstack-operators",
			expect:            []string{"openshift-machine-api", "openstack", "openstack-operators"},
		},
		{
			name:              "extra namespaces are ignored while cluster scoped",
			allowedNamespaces: "",
			extraNamespaces:   "openshift-machine-api",
			operatorNamespace: "openstack-operators",
			expect:            nil,
		},
		{
			name:              "an extra already allowed is not duplicated",
			allowedNamespaces: "openstack,openshift-machine-api",
			extraNamespaces:   "openshift-machine-api",
			operatorNamespace: "openstack-operators",
			expect:            []string{"openshift-machine-api", "openstack", "openstack-operators"},
		},
		{
			name:              "an invalid extra namespace is rejected",
			allowedNamespaces: "openstack",
			extraNamespaces:   "not a namespace",
			operatorNamespace: "openstack-operators",
			wantErr:           true,
		},
		{
			// An operator that always needs a namespace declares it itself
			// rather than depend on whoever renders its deployment.
			name:              "namespaces declared by the operator widen the cache",
			allowedNamespaces: "openstack",
			declaredExtras:    []string{"openshift-config-managed", "openshift-service-ca"},
			operatorNamespace: "openstack-operators",
			expect: []string{
				"openshift-config-managed", "openshift-service-ca",
				"openstack", "openstack-operators",
			},
		},
		{
			name:              "declared and env extras are merged",
			allowedNamespaces: "openstack",
			declaredExtras:    []string{"openshift-machine-api"},
			extraNamespaces:   "my-bmh-namespace",
			operatorNamespace: "openstack-operators",
			expect: []string{
				"my-bmh-namespace", "openshift-machine-api",
				"openstack", "openstack-operators",
			},
		},
		{
			name:              "a declared extra already allowed is not duplicated",
			allowedNamespaces: "openstack,openshift-machine-api",
			declaredExtras:    []string{"openshift-machine-api"},
			operatorNamespace: "openstack-operators",
			expect:            []string{"openshift-machine-api", "openstack", "openstack-operators"},
		},
		{
			name:              "declared extras are ignored while cluster scoped",
			allowedNamespaces: "",
			declaredExtras:    []string{"openshift-machine-api"},
			operatorNamespace: "openstack-operators",
			expect:            nil,
		},
		{
			name:              "an invalid declared extra is rejected",
			allowedNamespaces: "openstack",
			declaredExtras:    []string{"Not A Namespace"},
			operatorNamespace: "openstack-operators",
			wantErr:           true,
		},
		{
			name:              "operator namespace is added to the watched set",
			allowedNamespaces: "openstack",
			operatorNamespace: "openstack-operators",
			expect:            []string{"openstack", "openstack-operators"},
		},
		{
			name:              "operator namespace already listed is not duplicated",
			allowedNamespaces: "openstack,openstack-operators",
			operatorNamespace: "openstack-operators",
			expect:            []string{"openstack", "openstack-operators"},
		},
		{
			name:              "pre-configured namespaces are preserved",
			allowedNamespaces: "openstack",
			operatorNamespace: "openstack-operators",
			preConfigured:     map[string]cache.Config{"openstack-extra": {}},
			expect:            []string{"openstack", "openstack-extra", "openstack-operators"},
		},
		{
			name:              "invalid namespace is rejected",
			allowedNamespaces: "openstack,in valid",
			operatorNamespace: "openstack-operators",
			wantErr:           true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LEASE_DURATION", "")
			t.Setenv("RENEW_DEADLINE", "")
			t.Setenv("RETRY_PERIOD", "")
			t.Setenv(AllowedNamespacesEnvVar, tt.allowedNamespaces)
			t.Setenv(CacheExtraNamespacesEnvVar, tt.extraNamespaces)
			t.Setenv(OperatorNamespaceEnvVar, tt.operatorNamespace)

			options := ctrl.Options{}
			options.Cache.DefaultNamespaces = tt.preConfigured

			var opts []ManagerOption
			if tt.declaredExtras != nil {
				opts = append(opts, WithCacheExtraNamespaces(tt.declaredExtras...))
			}

			err := SetManagerOptions(&options, setupLog, opts...)
			if tt.wantErr {
				if err == nil {
					t.Errorf("SetManagerOptions() expected error but got none")
				}
				return
			} else if err != nil {
				t.Errorf("SetManagerOptions() unexpected error: %v", err)
				return
			}

			got := slices.Sorted(maps.Keys(options.Cache.DefaultNamespaces))
			if tt.expect == nil {
				if len(got) != 0 {
					t.Errorf("SetManagerOptions() expected a cluster scoped cache, got namespaces %v", got)
				}
				return
			}
			if !slices.Equal(got, tt.expect) {
				t.Errorf("SetManagerOptions() got = %v, want %v", got, tt.expect)
			}
		})
	}
}

func TestGetOperatorNamespace(t *testing.T) {
	tests := []struct {
		name              string
		operatorNamespace string
		podNamespace      string
		expect            string
	}{
		{
			name:              "OPERATOR_NAMESPACE wins",
			operatorNamespace: "openstack-operators",
			podNamespace:      "other",
			expect:            "openstack-operators",
		},
		{
			name:         "POD_NAMESPACE is the fallback",
			podNamespace: "other",
			expect:       "other",
		},
		{
			name:              "whitespace only is ignored",
			operatorNamespace: "  ",
			podNamespace:      "other",
			expect:            "other",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(OperatorNamespaceEnvVar, tt.operatorNamespace)
			t.Setenv(PodNamespaceEnvVar, tt.podNamespace)

			if got := GetOperatorNamespace(); got != tt.expect {
				t.Errorf("GetOperatorNamespace() got = %v, want %v", got, tt.expect)
			}
		})
	}
}

// TestGetAllowedNamespacesExcludesCacheExtras pins the separation the two
// variables exist for: OPENSTACK_CACHE_EXTRA_NAMESPACES widens the cache so an
// operator can read cluster resources, and must never reach a consumer using
// the allowed namespaces to decide what it is permitted to act on.
func TestGetAllowedNamespacesExcludesCacheExtras(t *testing.T) {
	t.Setenv(AllowedNamespacesEnvVar, "openstack")
	t.Setenv(CacheExtraNamespacesEnvVar, "openshift-machine-api")

	allowed, err := GetAllowedNamespaces()
	if err != nil {
		t.Fatalf("GetAllowedNamespaces() unexpected error: %v", err)
	}

	if !slices.Equal(allowed, []string{"openstack"}) {
		t.Errorf("GetAllowedNamespaces() got = %v, want [openstack]", allowed)
	}
}

// TestPreConfiguredNamespacesRestrictWhenClusterScoped pins what a caller that
// populates Cache.DefaultNamespaces itself gets when OPENSTACK_ALLOWED_NAMESPACES
// is unset: the map restricts the cache on its own, it is not additive. That is
// why namespaces an operator needs on top of the allowed ones go through
// WithCacheExtraNamespaces, which is ignored while cluster scoped.
func TestPreConfiguredNamespacesRestrictWhenClusterScoped(t *testing.T) {
	setupLog := logr.New(nil)

	t.Setenv("LEASE_DURATION", "")
	t.Setenv("RENEW_DEADLINE", "")
	t.Setenv("RETRY_PERIOD", "")
	t.Setenv(AllowedNamespacesEnvVar, "")
	t.Setenv(CacheExtraNamespacesEnvVar, "")
	t.Setenv(OperatorNamespaceEnvVar, "openstack-operators")

	options := ctrl.Options{}
	options.Cache.DefaultNamespaces = map[string]cache.Config{"openshift-machine-api": {}}

	if err := SetManagerOptions(&options, setupLog,
		WithCacheExtraNamespaces("openshift-config-managed")); err != nil {
		t.Fatalf("SetManagerOptions() unexpected error: %v", err)
	}

	got := slices.Sorted(maps.Keys(options.Cache.DefaultNamespaces))
	if !slices.Equal(got, []string{"openshift-machine-api"}) {
		t.Errorf("SetManagerOptions() got = %v, want [openshift-machine-api]", got)
	}
}

func TestInvalidNamespaceIsSentinel(t *testing.T) {
	t.Setenv(AllowedNamespacesEnvVar, "Not A Namespace")

	_, err := GetAllowedNamespaces()
	if !errors.Is(err, ErrInvalidNamespace) {
		t.Errorf("GetAllowedNamespaces() error should wrap ErrInvalidNamespace, got %v", err)
	}
}

// recordingSink - a logr.LogSink that keeps what was logged, so a test can
// assert on a diagnostic the same way it would on a return value.
type recordingSink struct {
	infos  []string
	errors []error
}

func (s *recordingSink) Init(logr.RuntimeInfo)          {}
func (s *recordingSink) Enabled(int) bool               { return true }
func (s *recordingSink) WithValues(...any) logr.LogSink { return s }
func (s *recordingSink) WithName(string) logr.LogSink   { return s }

func (s *recordingSink) Info(_ int, msg string, _ ...any) {
	s.infos = append(s.infos, msg)
}

func (s *recordingSink) Error(err error, _ string, _ ...any) {
	s.errors = append(s.errors, err)
}

// TestUnknownOperatorNamespaceIsReported pins that a namespace scoped manager
// whose own namespace can not be determined says so. The rendered service
// operator deployments set neither OPERATOR_NAMESPACE nor POD_NAMESPACE, so
// this rides on the service account namespace file, and when that is missing
// every cached read of a resource the operator owns fails with "unknown
// namespace for the cache". That is reported rather than returned, so an
// operator run out of cluster still starts.
func TestUnknownOperatorNamespaceIsReported(t *testing.T) {
	sink := &recordingSink{}
	setupLog := logr.New(sink)

	t.Setenv("LEASE_DURATION", "")
	t.Setenv("RENEW_DEADLINE", "")
	t.Setenv("RETRY_PERIOD", "")
	t.Setenv(AllowedNamespacesEnvVar, "openstack")
	t.Setenv(CacheExtraNamespacesEnvVar, "")
	t.Setenv(OperatorNamespaceEnvVar, "")
	t.Setenv(PodNamespaceEnvVar, "")

	if _, err := os.Stat(serviceAccountNamespaceFile); err == nil {
		t.Skipf("%s exists, the operator namespace is resolvable here", serviceAccountNamespaceFile)
	}

	options := ctrl.Options{}
	if err := SetManagerOptions(&options, setupLog); err != nil {
		t.Fatalf("SetManagerOptions() unexpected error: %v", err)
	}

	got := slices.Sorted(maps.Keys(options.Cache.DefaultNamespaces))
	if !slices.Equal(got, []string{"openstack"}) {
		t.Errorf("SetManagerOptions() got = %v, want [openstack]", got)
	}

	if !slices.ContainsFunc(sink.errors, func(err error) bool {
		return errors.Is(err, ErrUnknownOperatorNamespace)
	}) {
		t.Errorf("SetManagerOptions() should report ErrUnknownOperatorNamespace, logged %v", sink.errors)
	}
}

// TestClusterWideByObjectIsReported pins that the one way a Cache.ByObject
// entry escapes the restriction is visible: an empty but non nil Namespaces is
// the documented request for all namespaces for that kind, so it is honoured
// rather than rewritten, but it is reported.
func TestClusterWideByObjectIsReported(t *testing.T) {
	sink := &recordingSink{}
	setupLog := logr.New(sink)

	t.Setenv("LEASE_DURATION", "")
	t.Setenv("RENEW_DEADLINE", "")
	t.Setenv("RETRY_PERIOD", "")
	t.Setenv(AllowedNamespacesEnvVar, "openstack")
	t.Setenv(CacheExtraNamespacesEnvVar, "")
	t.Setenv(OperatorNamespaceEnvVar, "openstack-operators")

	clusterWide := &corev1.Secret{}
	options := ctrl.Options{}
	options.Cache.ByObject = map[client.Object]cache.ByObject{
		clusterWide:         {Namespaces: map[string]cache.Config{}},
		&corev1.ConfigMap{}: {Namespaces: map[string]cache.Config{"openstack": {}}},
		&corev1.Pod{}:       {},
	}

	if err := SetManagerOptions(&options, setupLog); err != nil {
		t.Fatalf("SetManagerOptions() unexpected error: %v", err)
	}

	if got := options.Cache.ByObject[clusterWide]; len(got.Namespaces) != 0 {
		t.Errorf("SetManagerOptions() should not rewrite 'Cache.ByObject', got %v", got.Namespaces)
	}

	if !slices.Contains(sink.infos, "manager cache stays cluster wide for some types") {
		t.Errorf("SetManagerOptions() should report the cluster wide types, logged %v", sink.infos)
	}
}
