import test from "node:test";
import assert from "node:assert/strict";
import {printTable, suggestions} from "./shell.js";

test("completion handles prefixes, shortcuts and qualified resource names", () => {
  const resources = [
    {resource:"pods", singularResource:"pod", shortNames:["po"], group:""},
    {resource:"pods", group:"metrics.k8s.io"},
    {resource:"deployments", singularResource:"deployment", shortNames:["deploy"], group:"apps"}
  ];
  assert.deepEqual(suggestions("oc ge", resources), ["get"]);
  assert.deepEqual(suggestions("oc des", resources), ["describe"]);
  assert.deepEqual(suggestions("con", resources), ["connect"]);
  assert.deepEqual(suggestions("kubectl describe po", resources), ["po", "pod", "pods"]);
  assert.deepEqual(suggestions("kubectl get po", resources), ["po", "pod", "pods"]);
  assert.deepEqual(suggestions("get deployments.a", resources), ["deployments.apps"]);
  assert.deepEqual(suggestions("get pods -o y", resources), ["yaml"]);
  assert.deepEqual(suggestions("get pod/router ", resources), []);
});

const table = {
  columnDefinitions:[{name:"Name"},{name:"Ready"},{name:"Node", priority:1}],
  rows:[{cells:["router",false,"worker-1"],object:{metadata:{name:"router",namespace:"ingress"}}}]
};

test("wide tables link to YAML in the row's namespace, independently of the prompt", () => {
  const result = printTable({table, all:true, wide:true, resource:"pods"});
  assert.deepEqual(result.headers, ["Namespace","Name","Ready","Node"]);
  assert.deepEqual(result.rows[0].values, ["ingress","router","false","worker-1"]);
  assert.equal(result.rows[0].command, "get pods/router -n ingress -o yaml");
  assert.equal(result.rows[0].describe, "describe pods/router -n ingress");
});

test("table-only resources omit object links and default output hides wide columns", () => {
  const result = printTable({table});
  assert.deepEqual(result.headers, ["Name","Ready"]);
  assert.equal(result.rows[0].command, "");
  assert.equal(result.rows[0].describe, "");
  assert.deepEqual(printTable({table:{rows:null}}).rows, []);
});

test("failed or empty discovery never produces a bogus completion", () => {
  assert.deepEqual(suggestions("get ", []), []);
  assert.deepEqual(suggestions("kubectl get x", [{resource:"unknown"}]), []);
});
