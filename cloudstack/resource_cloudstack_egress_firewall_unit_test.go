//
// Licensed to the Apache Software Foundation (ASF) under one
// or more contributor license agreements.  See the NOTICE file
// distributed with this work for additional information
// regarding copyright ownership.  The ASF licenses this file
// to you under the Apache License, Version 2.0 (the
// "License"); you may not use this file except in compliance
// with the License.  You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.
//

package cloudstack

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apache/cloudstack-go/v2/cloudstack"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// countingStub returns a server that records the API commands it receives and
// answers createEgressFirewallRule with a fresh rule id.
func countingStub(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		cmd := r.Form.Get("command")
		calls = append(calls, cmd)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(cmd, "createEgressFirewallRule"):
			w.Write([]byte(`{"createegressfirewallruleresponse":{"id":"rule-new","jobid":"j1"}}`))
		case strings.HasPrefix(cmd, "queryAsyncJobResult"):
			w.Write([]byte(`{"queryasyncjobresultresponse":{"jobid":"j1","jobstatus":1,"jobresult":{"success":true}}}`))
		default:
			w.Write([]byte(`{"listegressfirewallrulesresponse":{"count":0,"firewallrule":[]}}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func countCreateCalls(calls []string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, "createEgressFirewallRule") {
			n++
		}
	}
	return n
}

// A TCP rule with no ports must reach the API. The CloudStack API treats a
// createEgressFirewallRule call without startport/endport as "all ports", so
// the only way to express that through the provider is to omit ports — which
// currently issues no call at all and leaves Terraform reporting
// "Root object was present, but now absent" (issue #202).
func TestEgressFirewallTcpWithoutPortsCreatesOneRule(t *testing.T) {
	server, calls := countingStub(t)

	cs := cloudstack.NewClient(server.URL, "key", "secret", false)
	d := schema.TestResourceDataRaw(t, resourceCloudStackEgressFirewall().Schema, map[string]interface{}{
		"network_id": "net-1",
		"rule": []interface{}{map[string]interface{}{
			"protocol":  "tcp",
			"cidr_list": []interface{}{"10.0.0.0/8"},
		}},
	})
	d.SetId("fw-1")

	if err := resourceCloudStackEgressFirewallCreate(d, cs); err != nil {
		t.Fatalf("create returned an error: %s", err)
	}

	if got := countCreateCalls(*calls); got != 1 {
		t.Fatalf("protocol=tcp with no ports must create exactly one all-ports rule, got %d createEgressFirewallRule call(s); commands issued: %v", got, *calls)
	}
}

// The same must hold for UDP.
func TestEgressFirewallUdpWithoutPortsCreatesOneRule(t *testing.T) {
	server, calls := countingStub(t)

	cs := cloudstack.NewClient(server.URL, "key", "secret", false)
	d := schema.TestResourceDataRaw(t, resourceCloudStackEgressFirewall().Schema, map[string]interface{}{
		"network_id": "net-1",
		"rule": []interface{}{map[string]interface{}{
			"protocol":  "udp",
			"cidr_list": []interface{}{"10.0.0.0/8"},
		}},
	})
	d.SetId("fw-1")

	if err := resourceCloudStackEgressFirewallCreate(d, cs); err != nil {
		t.Fatalf("create returned an error: %s", err)
	}

	if got := countCreateCalls(*calls); got != 1 {
		t.Fatalf("protocol=udp with no ports must create exactly one all-ports rule, got %d createEgressFirewallRule call(s); commands issued: %v", got, *calls)
	}
}

// A rule that does name ports must still create one API call per port, so the
// fix above does not collapse the existing behaviour.
func TestEgressFirewallExplicitPortsCreateOneRulePerPort(t *testing.T) {
	server, calls := countingStub(t)

	cs := cloudstack.NewClient(server.URL, "key", "secret", false)
	d := schema.TestResourceDataRaw(t, resourceCloudStackEgressFirewall().Schema, map[string]interface{}{
		"network_id": "net-1",
		"rule": []interface{}{map[string]interface{}{
			"protocol":  "tcp",
			"cidr_list": []interface{}{"10.0.0.0/8"},
			"ports":     []interface{}{"80", "443"},
		}},
	})
	d.SetId("fw-1")

	if err := resourceCloudStackEgressFirewallCreate(d, cs); err != nil {
		t.Fatalf("create returned an error: %s", err)
	}

	if got := countCreateCalls(*calls); got != 2 {
		t.Fatalf("two explicit ports must create two rules, got %d call(s); commands issued: %v", got, *calls)
	}
}

// Create followed by Read must leave the resource in state. Create alone is not
// enough: Read dispatches on protocol, and a bare tcp/udp rule has no ports to
// iterate, so a rule tracked only in `uuids["all"]` would be dropped here and
// the id cleared — the same "Root object was present, but now absent" symptom.
func TestEgressFirewallTcpWithoutPortsSurvivesRead(t *testing.T) {
	created := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		cmd := r.Form.Get("command")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(cmd, "createEgressFirewallRule"):
			created = true
			w.Write([]byte(`{"createegressfirewallruleresponse":{"id":"rule-new","jobid":"j1"}}`))
		case strings.HasPrefix(cmd, "queryAsyncJobResult"):
			w.Write([]byte(`{"queryasyncjobresultresponse":{"jobid":"j1","jobstatus":1,"jobresult":{"success":true}}}`))
		case strings.HasPrefix(cmd, "listEgressFirewallRules"):
			if !created {
				w.Write([]byte(`{"listegressfirewallrulesresponse":{"count":0,"firewallrule":[]}}`))
				return
			}
			// The API returns the rule with no startport/endport: all ports.
			w.Write([]byte(`{"listegressfirewallrulesresponse":{"count":1,"firewallrule":[{"id":"rule-new","protocol":"tcp","cidrlist":"10.0.0.0/8","traffictype":"Egress"}]}}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()

	cs := cloudstack.NewClient(server.URL, "key", "secret", false)
	d := schema.TestResourceDataRaw(t, resourceCloudStackEgressFirewall().Schema, map[string]interface{}{
		"network_id": "net-1",
		"rule": []interface{}{map[string]interface{}{
			"protocol":  "tcp",
			"cidr_list": []interface{}{"10.0.0.0/8"},
		}},
	})
	d.SetId("rule-new")

	if err := resourceCloudStackEgressFirewallCreate(d, cs); err != nil {
		t.Fatalf("create returned an error: %s", err)
	}
	if err := resourceCloudStackEgressFirewallRead(d, cs); err != nil {
		t.Fatalf("read returned an error: %s", err)
	}

	if d.Id() == "" {
		t.Fatal("Read cleared the id after a successful create: the all-ports tcp rule was not matched in state")
	}
	if got := d.Get("rule").(*schema.Set).Len(); got != 1 {
		t.Fatalf("expected the tcp rule to remain in state, got %d rule(s)", got)
	}
}
