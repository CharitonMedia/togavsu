"""Restricted T3 MCP stdio adapter. Install beside existing SSH identity/known_hosts."""
import json
import re
import subprocess
import tempfile
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent
SSH = r"C:\Windows\System32\OpenSSH\ssh.exe"
T3_PR_IDS = (318, 313, 408, 409, 410, 411, 415)
ALL_PR_IDS = T3_PR_IDS + (362, 363, 364, 365, 366)
DISPATCH_PR_IDS = T3_PR_IDS + (364,)
TOOLS = [
    {"name": "controller_status", "description": "Read LawLab Togavsu hold state, approved routes and budget.", "inputSchema": {"type": "object", "properties": {}, "additionalProperties": False}, "annotations":{"readOnlyHint":True}},
    {"name": "pr_contract", "description": "Read live PR and the owner's frozen acceptance contract.", "inputSchema": {"type":"object","properties":{"pr":{"type":"integer","enum":list(ALL_PR_IDS)}},"required":["pr"],"additionalProperties":False},"annotations":{"readOnlyHint":True}},
    {"name":"request_dispatch","description":"Queue only T3's approved core remediation PRs or the already transferred Pasu runtime PR.","inputSchema":{"type":"object","properties":{"pr":{"type":"integer","enum":list(DISPATCH_PR_IDS)}},"required":["pr"],"additionalProperties":False}},
    {"name":"request_disposition","description":"Direct the controller to repair current locked findings or rebuild the broken implementation on your assigned T3 PR, preserving its history and acceptance lock. Use the exact current 40-character head from pr_contract. No arbitrary prompt, direct push or merge.","inputSchema":{"type":"object","properties":{"pr":{"type":"integer","enum":list(DISPATCH_PR_IDS)},"head":{"type":"string","pattern":"^[0-9a-f]{40}$"},"mode":{"type":"string","enum":["repair","rebuild"]}},"required":["pr","head","mode"],"additionalProperties":False}},
]

def command_for(name, a):
    if name=="controller_status" and a=={}: return "status"
    if name=="pr_contract" and set(a)=={"pr"} and type(a["pr"]) is int and a["pr"] in ALL_PR_IDS:
        return "contract "+str(a["pr"])
    if name=="request_dispatch" and set(a)=={"pr"} and type(a["pr"]) is int and a["pr"] in DISPATCH_PR_IDS:
        return "request "+str(a["pr"])
    if (name=="request_disposition" and set(a)=={"pr","mode","head"} and type(a["pr"]) is int
        and a["pr"] in DISPATCH_PR_IDS and a["mode"] in ("repair","rebuild") and isinstance(a["head"],str)
        and re.fullmatch(r"[0-9a-f]{40}",a["head"])):
        return "disposition "+str(a["pr"])+" "+a["mode"]+" "+a["head"]
    raise ValueError("Unsupported scoped call")

def call(command):
    with tempfile.TemporaryFile(mode="w+b") as out:
        result=subprocess.run([SSH,"-n","-o","BatchMode=yes","-o","IdentitiesOnly=yes","-o","StrictHostKeyChecking=yes",
            "-o","UserKnownHostsFile="+str(ROOT/"known_hosts"),"-o","ConnectTimeout=8","-i",str(ROOT/"id_ed25519"),
            "patrick@100.119.108.73",command],stdin=subprocess.DEVNULL,stdout=out,stderr=subprocess.DEVNULL,timeout=60)
        out.seek(0);response=out.read().decode("utf-8")
    if result.returncode!=0:
        raise RuntimeError("LawLab scoped control connection refused or unavailable")
    return json.loads(response)

def reply(i,result=None,error=None):
    print(json.dumps({"jsonrpc":"2.0","id":i,**({"error":error} if error else {"result":result})},separators=(",",":")),flush=True)

def main():
    for line in sys.stdin:
        msg={}
        try:
            msg=json.loads(line)
            if "id" not in msg: continue
            i=msg["id"];method=msg.get("method");params=msg.get("params") or {}
            if method=="initialize":reply(i,{"protocolVersion":params.get("protocolVersion","2025-03-26"),"capabilities":{"tools":{"listChanged":False}},"serverInfo":{"name":"togavsu-controller","version":"1.2.0"}})
            elif method=="ping":reply(i,{})
            elif method=="tools/list":reply(i,{"tools":TOOLS})
            elif method=="tools/call":
                command=command_for(params.get("name"),params.get("arguments",{}))
                try:reply(i,{"content":[{"type":"text","text":json.dumps(call(command),indent=2)}]})
                except Exception:reply(i,{"content":[{"type":"text","text":"Controller unavailable or scoped operation refused."}],"isError":True})
            else:reply(i,error={"code":-32601,"message":"Method not found"})
        except Exception:
            if "id" in msg:reply(msg["id"],error={"code":-32602,"message":"Invalid request"})
if __name__=="__main__":main()
