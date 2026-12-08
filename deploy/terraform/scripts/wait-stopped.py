#!/usr/bin/env python3
"""Copied from veeam-vpc-restore@14e0e58 deploy/terraform/scripts/wait-stopped.py; changed: User-Agent name.

Wait until a VPC virtual server is stopped. Used by the module to wait for the image build VSI, which
powers itself off when the worker tools are installed and checked.

Reads IC_API_KEY (the same environment variable the IBM provider uses) and never prints it.
Arguments: region instance-id timeout-minutes. Standard library only."""
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

region, instance_id, timeout_min = sys.argv[1], sys.argv[2], float(sys.argv[3])
api_key = os.environ.get("IC_API_KEY") or os.environ.get("IBMCLOUD_API_KEY")
if not api_key:
    sys.exit("IC_API_KEY is not set: the provider's key is needed here to read the build VSI's state")


def call(req, what):
    # Python's default User-Agent is refused by IBM's edge (HTTP 403, error 1010), so name the script.
    req.add_header("User-Agent", "v2v-terraform/1.0")
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            return json.load(r)
    except urllib.error.HTTPError as e:
        sys.exit("%s: HTTP %d %s" % (what, e.code, e.read()[:300].decode("utf-8", "replace")))


def token():
    body = urllib.parse.urlencode({"grant_type": "urn:ibm:params:oauth:grant-type:apikey", "apikey": api_key}).encode()
    req = urllib.request.Request("https://iam.cloud.ibm.com/identity/token", data=body,
                                 headers={"Content-Type": "application/x-www-form-urlencoded", "Accept": "application/json"})
    return call(req, "IAM token")["access_token"]


url = "https://%s.iaas.cloud.ibm.com/v1/instances/%s?version=2024-11-01&generation=2" % (region, instance_id)
deadline = time.time() + timeout_min * 60
tok, tok_at = token(), time.time()
last = ""
while time.time() < deadline:
    if time.time() - tok_at > 1800:
        tok, tok_at = token(), time.time()
    inst = call(urllib.request.Request(url, headers={"Authorization": "Bearer " + tok}), "read build VSI")
    status = inst.get("status")
    if status != last:
        print("build VSI status: %s" % status, flush=True)
        last = status
    if status == "stopped":
        sys.exit(0)
    if status == "failed":
        sys.exit("the build VSI failed to start: %s" % json.dumps(inst.get("status_reasons")))
    time.sleep(20)
sys.exit("the build VSI did not power off within %g minutes. cloud-init did not finish its checks, so no image "
         "was made. Read its console: ibmcloud is instance-console-... or the serial log of %s" % (timeout_min, instance_id))
