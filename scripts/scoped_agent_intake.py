#!/usr/bin/python3
"""Restricted T3 link: exact assigned PR status, queue and repair/rebuild direction only."""
import json
import os
from pathlib import Path
import re
import sqlite3
import subprocess
import sys
import datetime as dt
from zoneinfo import ZoneInfo
home=Path.home()
repo=home/'togavsu-control'
control=home/'.local/share/togavsu-controller'
config=home/'.config/togavsu-controller'
allowed={313,318,362,363,364,365,366,408,409,410,411,415}
def gh(*args):
    return json.loads(subprocess.check_output(['/usr/bin/gh',*args],cwd=repo,timeout=20,stderr=subprocess.DEVNULL))
def locks():
    return json.loads(subprocess.check_output(['/usr/bin/git','-C',str(repo),'show','HEAD:docs/build/acceptance-locks.json'],timeout=10))['contracts']
def scoped(*args,scope="t3"):
    return json.loads(subprocess.check_output(['/usr/bin/python3',str(repo/'scripts/scoped_pr_intake.py'),scope,*args],cwd=repo,timeout=45,stderr=subprocess.DEVNULL))
def status():
    policy=json.loads((config/'build-model-policy.json').read_text())
    plans={}
    for label,p,state in [('main',control/'controller-plan.json','.build-state'),('batch2',home/'.local/share/togavsu-controller-batch2/batch2-plan.json','.build-state-batch2')]:
        plan=json.loads(p.read_text())
        plans[label]={'STOP':(repo/state/'STOP').is_file(),'backend':plan.get('worker_backend'),'held_tasks':len(plan.get('held_tasks',[])),'max_lanes':plan.get('max_implementation_agents')}
    day=dt.datetime.now(ZoneInfo('America/Chicago')).date().isoformat()
    with sqlite3.connect('file:'+str(config/'build-budget.sqlite3')+'?mode=ro',uri=True) as db:
        cents,=db.execute('SELECT COALESCE(SUM(cents),0) FROM calls WHERE day=? OR finished=? OR finished IS NULL',(day,day)).fetchone()
    return {'connection':'LawLab Togavsu controller','access':'T3 status, exact assigned PR queue and repair/rebuild direction; no shell, approval, arbitrary prompt, direct source write or credentials','scoped_t3':scoped('status'),'t3_runtime':contract(364),'plans':plans,'day':day,'paid_cap_usd':39,'reserved_usd':cents/100,'non_zdr_public_synthetic_only':policy.get('allow_non_zdr_public_build',False),'migration':'locked, excluded','assigned_prs':{str(n):('approved contract recorded' if 'pr:'+str(n) in locks() else 'HOLD: owner approval required') for n in sorted(allowed)}}
def contract(n):
    if n not in allowed: raise ValueError('PR not assigned')
    p=gh('pr','view',str(n),'--json','number,title,baseRefName,headRefOid,isDraft,state')
    lock=locks().get('pr:'+str(n))
    lane=scoped('status',scope="pasu" if n==364 else "t3") if n in (318,313,364,408,409,410,411,415) else {}
    transferred=True
    if n==364:
        records=json.loads((repo/'.build-state-scoped-pasu/lane-agents.json').read_text())
        transferred=any(a.get("pr")==364 and a.get("owner_transfer",{}).get("to")=="t3"
                        and a.get("worker") in ("openrouter","cheaper-free","cheaper-paid") for a in records.values())
    return {'pr':p,'approval':lock,'dispatch_authorized':bool(transferred and lock and str(n) in lane.get('requested',{}) and not lane.get('STOP')), 'lane':lane,'note':'Owner batch authorization recorded; scoped controller checks dependencies, exact revisions and protections before dispatch.'}
try:
    cmd=os.environ.get('SSH_ORIGINAL_COMMAND','')
    if cmd=='status': result=status()
    elif re.fullmatch(r'contract [0-9]+',cmd): result=contract(int(cmd.split()[1]))
    elif re.fullmatch(r'request (318|313|408|409|410|411|415)',cmd): result=scoped('request',cmd.split()[1])
    elif cmd=='request 364':
        sys.path.insert(0,str(repo/'scripts'))
        from scoped_pr_intake import t3_runtime_request
        result=t3_runtime_request()
    elif re.fullmatch(r'disposition (318|313|364|408|409|410|411|415) (repair|rebuild) [0-9a-f]{40}',cmd):
        sys.path.insert(0,str(repo/'scripts'))
        from scoped_pr_intake import agent_disposition_command
        _,number,mode,head=cmd.split()
        result=agent_disposition_command("t3",int(number),mode,head)
    else: raise ValueError('Unsupported operation; allowed: status, contract PR, request 318/313/364/408/409/410/411/415, disposition PR repair|rebuild EXACT_HEAD')
    print(json.dumps(result,separators=(',',':')))
except Exception:
    print(json.dumps({'error':'Scoped operation refused or unavailable'}))
    sys.exit(1)
