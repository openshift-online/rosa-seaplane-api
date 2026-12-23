import test from "node:test";
import assert from "node:assert/strict";
import {category, fromStatement, recipes, selection, statement} from "./cedar.js";

const target = {account:"123456789012", region:"us-east-1"};
const cluster = "550e8400-e29b-41d4-a716-446655440000";
const catalog = {
  ReadOnly:{}, ClusterAdmin:{}, NodePoolAdmin:{}, RegionalAttachmentAdmin:{}, PolicyAdmin:{}, AllActions:{},
  ListClusters:{resources:["Collection"],parents:["ReadOnly","AllActions"]},
  DescribeCluster:{resources:["Cluster"],parents:["ReadOnly","AllActions"]},
  CreateCluster:{resources:["Cluster"],parents:["ClusterAdmin","AllActions"]},
  UpdateCluster:{resources:["Cluster"],parents:["ClusterAdmin","AllActions"]},
  UpdateClusterConfig:{resources:["Cluster"],parents:["ClusterAdmin","AllActions"]},
  DeleteCluster:{resources:["Cluster"],parents:["ClusterAdmin","AllActions"]},
  ListNodePools:{resources:["Collection"],parents:["ReadOnly","AllActions"]},
  DescribeNodePool:{resources:["NodePool"],parents:["ReadOnly","AllActions"]},
  UpdateNodePool:{resources:["NodePool"],parents:["NodePoolAdmin","AllActions"]},
  ScaleNodePool:{resources:["NodePool"],parents:["NodePoolAdmin","AllActions"]},
  ListOIDCConfigs:{resources:["Collection"],parents:["ReadOnly","AllActions"]},
  DescribeOIDCConfig:{resources:["OIDCConfig"],parents:["ReadOnly","AllActions"]},
  LabelResource:{resources:["Cluster","NodePool","OIDCConfig","DNSReservation"],parents:["AllActions"]},
  CreateAttachmentRegional:{resources:["Collection"],parents:["RegionalAttachmentAdmin","PolicyAdmin"]},
  CreateAttachment:{resources:["Collection"],parents:["PolicyAdmin"]}
};
const build = spec => statement(catalog,spec,target);

test("recipes generate one statement, reopen losslessly and keep grants separate", () => {
  assert.equal(Object.keys(recipes).length,7);
  for (const spec of Object.values(recipes)) {
    const {content} = build(spec);
    assert.equal(content.split(";").length,2);
    assert.equal(build(fromStatement(catalog,content,target)).content,content);
    assert.ok(!content.includes("arn:"));
  }
  assert.match(build(recipes["Read-only developer"]).content,/action in Seaplane::Action::"ReadOnly"/);
  assert.match(build(recipes["Prevent deletion of production clusters"]).content,/^forbid\([\s\S]*action == Seaplane::Action::"DeleteCluster"/);
  assert.deepEqual(recipes["OIDC configuration reader"].actions,["ListOIDCConfigs","DescribeOIDCConfig"]);
  assert.deepEqual(recipes["Regional access administrator"].actions,["RegionalAttachmentAdmin"]);
  assert.match(build({actions:["PolicyAdmin","CreateAttachment"]}).warnings.join(" "),/global attachment/);
});

test("incompatible conditions block generation even after a group or action changes", () => {
  const label = ["Team","dev"];
  for (const actions of [["ListClusters"],["ReadOnly"],["AllActions"],["ClusterAdmin","ListClusters"]]) {
    assert.equal(selection(catalog,actions).can.label,false);
    assert.throws(() => build({actions,label}),/individual/);
  }
  assert.throws(() => build({actions:["ClusterAdmin"],cluster}),/existing/);
  assert.throws(() => build({actions:["UpdateCluster"],requested:label}),/Requested/);
  assert.throws(() => build({actions:["NodePoolAdmin"],cluster,region:"us-west-2"}),/same region/);
  assert.equal(category("ListNodePools",catalog.ListNodePools),"Node pools");
  assert.equal(category("ClusterAdmin",catalog.ClusterAdmin),"Action groups");
});

test("resource scope uses the parent's full Cedar ID and UTC end hour is exclusive", () => {
  const spec = {actions:["NodePoolAdmin"],cluster,region:target.region,label:["example.org/team","dev"],
    hours:{weekdays:true,start:9,end:17}};
  const {content} = build(spec);
  assert.ok(content.includes('resource in Seaplane::Cluster::"123456789012/us-east-1/'+cluster+'"'));
  assert.ok(content.includes('resource.hasTag("example.org/team") && resource.getTag("example.org/team") == "dev"'));
  assert.match(content,/dayOfWeek >= 1 && context.requestTime.dayOfWeek <= 5/);
  assert.match(content,/hour >= 9 && context.requestTime.hour < 17/);
  assert.equal(build(fromStatement(catalog,content,target)).content,content);
  assert.equal(fromStatement(catalog,content,{...target,account:"999999999999"}),undefined);
  assert.throws(() => build({...spec,hours:{start:10,end:10}}));
});

test("new label conditions distinguish request tags, including an empty value", () => {
  const spec = {actions:["LabelResource"],label:["Team","dev"],requested:["Environment",""]};
  const {content} = build(spec);
  assert.ok(content.includes('context.requestLabels.hasTag("Environment") && context.requestLabels.getTag("Environment") == ""'));
  assert.equal(build(fromStatement(catalog,content,target)).content,content);
});

test("raw drafts with comments, templates, extra clauses or unrecognized actions are never approximated", () => {
  const {content} = build({actions:["DescribeCluster"]});
  for (const raw of ["// keep\n"+content,content.replace("principal","principal in ?principal"),
    content.replace(";"," unless { true };"),content.replace("DescribeCluster","Unknown"),content+content]) {
    assert.equal(fromStatement(catalog,raw,target),undefined);
  }
});

test("dependency warnings account for groups without adding actions", () => {
  const scaling = build({actions:["ScaleNodePool"]});
  assert.match(scaling.warnings.join(" "),/UpdateNodePool/);
  assert.ok(!scaling.content.includes("UpdateNodePool"));
  assert.ok(!build({actions:["NodePoolAdmin"]}).warnings.join(" ").includes("also requires UpdateNodePool"));
  assert.match(build({actions:["UpdateClusterConfig"]}).warnings.join(" "),/requires UpdateCluster/);
  assert.ok(!build({actions:["ClusterAdmin"]}).warnings.join(" ").includes("requires UpdateCluster"));
});

test("reject malformed fields, unselected actions and reserved labels", () => {
  const actions = ["DescribeCluster"];
  for (const spec of [{actions:[]},{actions:["toString"]},{actions:["NotReal"]},{actions,effect:"allow"},
    {actions,label:["seaplane.io/internal","bad"]},{actions,label:["Team",'dev" || true']},
    {actions,cluster:"../foo"},{actions,region:'us-east-1" || true'}]) assert.throws(() => build(spec));
});
