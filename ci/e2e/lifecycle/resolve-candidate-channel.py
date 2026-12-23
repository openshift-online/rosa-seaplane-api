"""Print the candidate channel to use for a lifecycle hosted-cluster sanity check.

Read the branch under test from Prow's working checkout in JOB_SPEC. Query
GET /api/v0/channels with the test customer's AWS profile to find candidates
that have a default release. A release branch targets its matching channel
(e.g. release-5.3 uses candidate-5.3). If that channel is unavailable, warn
and use the nearest older candidate in the same major. Non-release branches
such as main use the newest candidate. Selection starts at 5.1.

The suite passes the channel name to Seaplane when it creates the cluster.
Seaplane resolves the release image.
"""

import json
import os
import re
import subprocess
import sys

MINIMUM_MINOR = (5, 1)


def json_object(raw, source):
    try:
        value = json.loads(raw)
    except (ValueError, RecursionError) as error:
        raise ValueError(f"invalid {source} JSON: {error}") from error
    if not isinstance(value, dict):
        raise ValueError(f"{source} must be an object")
    return value


def required_string(obj, key, context):
    value = obj.get(key)
    if not isinstance(value, str) or not value.strip():
        raise ValueError(f"{context}.{key} must be a nonempty string")
    return value


def working_branch(job):
    # Prow rehearsals can mark an extra checkout as the working directory.
    # Otherwise use the primary checkout, or the first extra one for periodics.
    refs = [job["refs"]] if job.get("refs") is not None else []
    extra = job.get("extra_refs")
    if extra is not None:
        if not isinstance(extra, list):
            raise ValueError("JOB_SPEC.extra_refs must be an array")
        refs.extend(extra)
    if not refs:
        raise ValueError("no working checkout in JOB_SPEC")

    for ref in refs:
        if not isinstance(ref, dict):
            raise ValueError("each JOB_SPEC checkout must be an object")
        if not isinstance(ref.get("workdir", False), bool):
            raise ValueError("JOB_SPEC checkout.workdir must be a boolean")
        if "base_ref" in ref:
            required_string(ref, "base_ref", "JOB_SPEC checkout")
    checkout = next((ref for ref in refs if ref.get("workdir")), refs[0])
    return required_string(checkout, "base_ref", "JOB_SPEC working checkout")


def minor_version(name, prefix):
    match = re.fullmatch(prefix + r"-([0-9]+)\.([0-9]+)", name)
    if match:
        return int(match[1]), int(match[2])
    return None


def installable_channel_names():
    endpoint = os.environ.get("E2E_BASE_URL") or os.environ["BASE_URL"]
    region = os.environ.get("AWS_REGION") or "us-east-1"
    response = subprocess.check_output(
        ["awscurl", "--service", "execute-api", "--region", region,
         "--fail-with-body", endpoint.rstrip("/") + "/api/v0/channels"],
        env={**os.environ, "AWS_PROFILE": os.environ["CUSTOMER_AWS_PROFILE"]},
    )
    catalog = json_object(response, "channel catalog")
    if not isinstance(catalog.get("items"), list):
        raise ValueError("channel catalog items must be an array")
    for index, channel in enumerate(catalog["items"]):
        entry = f"channel catalog items[{index}]"
        if not isinstance(channel, dict):
            raise ValueError(f"{entry} must be an object")
        name = required_string(channel, "name", entry)
        default = channel.get("default")
        if default is None:
            continue
        if not isinstance(default, dict):
            raise ValueError(f"{entry}.default must be an object")
        required_string(default, "version", f"{entry}.default")
        required_string(default, "image", f"{entry}.default")
        yield name


def resolve_channel(branch):
    target = minor_version(branch, "release")
    if target is not None and target < MINIMUM_MINOR:
        raise ValueError(f"{branch} is unsupported: lifecycle release branches start at release-5.1")

    eligible = {}
    for name in installable_channel_names():
        minor = minor_version(name, "candidate")
        if minor is None or minor < MINIMUM_MINOR:
            continue
        if target is not None and (minor[0] != target[0] or minor > target):
            continue
        eligible[minor] = name

    if not eligible:
        raise ValueError(f"no installable candidate channel for branch {branch}")
    newest = max(eligible)
    if target is not None and newest < target:
        print(f"WARNING: falling back from {branch} to {eligible[newest]}", file=sys.stderr)
    return eligible[newest]


if __name__ == "__main__":
    try:
        branch = working_branch(json_object(os.environ["JOB_SPEC"], "JOB_SPEC"))
        print(resolve_channel(branch))
    except (KeyError, ValueError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(f"ERROR: {error}")
