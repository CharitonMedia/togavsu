"""Retrain Togavsu's category model on the firm's own documents.

Reads the training file Doc Tender's admin tab downloads (one JSON object per line:
name, text, category, corrected), sets part of it aside as a test set, fine-tunes the
model the firm runs now on the rest, and scores the old and the new model on the test
set. The new model goes to the output folder with report.json beside it. Nothing is
swapped in: the firm decides from the report.

    python /opt/laya/train.py --train /work/category-training.jsonl --out /work/model-new

Runs on a graphics card when one is available, otherwise on the processor (slowly).
Never reaches the internet: everything it needs is in the model folder.
"""
import argparse
import json
import math
import os
import random
import shutil
import sys
from pathlib import Path

import torch
from safetensors.torch import load_file, save_file
from transformers import AutoTokenizer

import laya
from laya.common import QTYPES, build_model, build_sequence, proper_reward, render_options

STATE_CHARS = 6000  # the shape the server sends: "File: <name>\n<text>", cut at 6000
HEAD_MAX_LEN = 384  # 17 category descriptions need about 324 tokens
MAX_LEN = 1024
SEED = 20260922


def load_question(model_dir, explicit):
    for path in [explicit, Path(model_dir) / "question.json", Path(__file__).with_name("question.json")]:
        if path and Path(path).exists():
            with open(path, encoding="utf-8") as fh:
                q = json.load(fh)
            return next(iter(q)), q[next(iter(q))]
    sys.exit("no question.json found")


def read_rows(path, choices):
    rows, skipped = [], 0
    with open(path, encoding="utf-8") as fh:
        for line in fh:
            line = line.strip()
            if not line:
                continue
            r = json.loads(line)
            if r.get("category") not in choices or not r.get("text", "").strip():
                skipped += 1
                continue
            r["state"] = ("File: %s\n%s" % (r.get("name", ""), r["text"]))[:STATE_CHARS]
            rows.append(r)
    return rows, skipped


def split(rows, share):
    """A test set of about `share` of each category, so a rare category is tested too."""
    by_cat = {}
    for r in rows:
        by_cat.setdefault(r["category"], []).append(r)
    rng = random.Random(SEED)
    train, test = [], []
    for cat in sorted(by_cat):
        group = by_cat[cat][:]
        rng.shuffle(group)
        n = int(round(len(group) * share)) if len(group) >= 4 else 0
        test.extend(group[:n])
        train.extend(group[n:])
    return train, test


def item(tokenizer, question, state, gold):
    keys = list(question["criteria"].keys())
    target = [1.0 if k == gold else 0.0 for k in keys]
    seq, markers = build_sequence(
        tokenizer, state, {"t": question["type"], "ins": question["instructions"], "crit": question["criteria"]}, MAX_LEN, HEAD_MAX_LEN
    )
    if len(markers) != len(render_options({"t": question["type"], "crit": question["criteria"]})):
        return None
    return {"ids": seq, "markers": markers, "qtype": QTYPES[question["type"]], "target": target, "label": keys.index(gold)}


def collate(items, pad_id):
    b, seq_len, kmax = len(items), max(len(i["ids"]) for i in items), max(len(i["markers"]) for i in items)
    ids = torch.full((b, seq_len), pad_id, dtype=torch.long)
    att = torch.zeros((b, seq_len), dtype=torch.long)
    pos = torch.zeros((b, kmax), dtype=torch.long)
    mask = torch.zeros((b, kmax), dtype=torch.bool)
    target = torch.zeros((b, kmax), dtype=torch.float32)
    for k, it in enumerate(items):
        n, m = len(it["ids"]), len(it["markers"])
        ids[k, :n] = torch.tensor(it["ids"])
        att[k, :n] = 1
        pos[k, :m] = torch.tensor(it["markers"])
        mask[k, :m] = True
        target[k, : len(it["target"])] = torch.tensor(it["target"])
    return ids, att, pos, mask, target, torch.tensor([it["qtype"] for it in items], dtype=torch.long)


def fit_temperature(samples):
    if len(samples) < 10:
        return 1.0
    kmax = max(len(lg) for lg, _ in samples)
    logits = torch.full((len(samples), kmax), -1e4)
    targets = torch.zeros((len(samples), kmax))
    for k, (lg, tg) in enumerate(samples):
        logits[k, : len(lg)] = torch.as_tensor(lg)
        targets[k, : len(tg)] = torch.as_tensor(tg, dtype=torch.float32)
    log_t = torch.zeros(1, requires_grad=True)
    opt = torch.optim.LBFGS([log_t], lr=0.1, max_iter=100)

    def closure():
        opt.zero_grad()
        loss = -(targets * torch.log_softmax(logits / log_t.exp(), -1)).sum(-1).mean()
        loss.backward()
        return loss

    opt.step(closure)
    return float(torch.clamp(log_t.exp(), 0.1, 10.0).item())


def finetune(args, model_dir, out_dir, train_items, device):
    with open(Path(model_dir) / "rl_agent_config.json") as fh:
        cfg = json.load(fh)
    cfg.update({"max_len": MAX_LEN, "head_max_len": HEAD_MAX_LEN, "gradient_checkpointing": True})
    tokenizer = AutoTokenizer.from_pretrained(Path(model_dir) / "tokenizer")
    model = build_model(cfg, encoder_dir=Path(model_dir) / "encoder")
    model.load_state_dict(load_file(str(Path(model_dir) / "model.safetensors")), strict=True)
    model.float()
    model.encoder.gradient_checkpointing_enable(gradient_checkpointing_kwargs={"use_reentrant": False})
    model.head_checkpointing = True
    model.to(device).train()

    rng = random.Random(SEED)
    order = list(range(len(train_items)))
    rng.shuffle(order)
    n_calib = min(400, len(train_items) // 10)
    calib = [train_items[i] for i in order[:n_calib]]
    fit = [train_items[i] for i in order[n_calib:]]

    enc = [p for n, p in model.named_parameters() if "encoder." in n]
    head = [p for n, p in model.named_parameters() if "encoder." not in n]
    opt = torch.optim.AdamW([{"params": enc, "lr": args.encoder_lr}, {"params": head, "lr": args.head_lr}], weight_decay=0.01)
    updates = max(1, math.ceil(len(fit) / args.micro_batch / args.grad_accum) * args.epochs)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=updates, eta_min=1e-6)
    print("device %s; %d training items, %d for calibration; %d epochs" % (device, len(fit), len(calib), args.epochs), flush=True)

    for epoch in range(args.epochs):
        random.Random(42 + epoch).shuffle(fit)
        opt.zero_grad(set_to_none=True)
        sigma = 0.4 + (0.1 - 0.4) * epoch / max(1, args.epochs - 1)
        total, steps = 0.0, 0
        for start in range(0, len(fit), args.micro_batch):
            ids, att, pos, mask, target, qtype = [t.to(device) for t in collate(fit[start : start + args.micro_batch], tokenizer.pad_token_id)]
            logits, act = model(ids, att, pos, mask, qtype)
            logits = logits.float()
            k = mask.sum(-1, keepdim=True).float()
            eps = torch.randn((4,) + logits.shape, device=device) * sigma * mask
            eps = (eps - eps.sum(-1, keepdim=True) / k) * mask
            noisy = logits.detach().unsqueeze(0) + eps
            probs = torch.softmax(noisy.masked_fill(~mask, -1e4), -1)
            with torch.no_grad():
                reward = proper_reward(probs, target.unsqueeze(0), qtype, mask, w_sph=0.75, w_rps=1.0)
                adv = reward - reward.mean(0, keepdim=True)
                adv = adv / (adv.std() + 1e-6)
            logp = -(((noisy - logits.unsqueeze(0)) ** 2) * mask).sum(-1) / (2 * sigma**2)
            loss_rl = -(adv * logp).mean()
            loss_ce = -(target * torch.log_softmax(logits.masked_fill(~mask, -1e4), -1)).sum(-1).mean()
            loss = (loss_rl + loss_ce + 0.0 * act.sum()) / args.grad_accum
            loss.backward()
            steps += 1
            if steps % args.grad_accum == 0 or start + args.micro_batch >= len(fit):
                torch.nn.utils.clip_grad_norm_(model.parameters(), 1.0)
                opt.step()
                sched.step()
                opt.zero_grad(set_to_none=True)
            total += loss.item() * args.grad_accum
            if steps % 50 == 0:
                print("epoch %d/%d, step %d, loss %.4f" % (epoch + 1, args.epochs, steps, loss.item() * args.grad_accum), flush=True)
        print("epoch %d/%d done, average loss %.4f" % (epoch + 1, args.epochs, total / max(1, steps)), flush=True)

    model.eval()
    samples = [[] for _ in range(3)]
    with torch.no_grad():
        for start in range(0, len(calib), args.micro_batch):
            chunk = calib[start : start + args.micro_batch]
            ids, att, pos, mask, target, qtype = [t.to(device) for t in collate(chunk, tokenizer.pad_token_id)]
            logits, _ = model(ids, att, pos, mask, qtype)
            for k, it in enumerate(chunk):
                samples[it["qtype"]].append((logits[k, : len(it["markers"])].float().cpu(), it["target"]))
    cfg["temperature"] = [fit_temperature(g) if g else 1.2 for g in samples]
    cfg["fine_tuned"] = True
    cfg.pop("temperature_by_options", None)

    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)
    save_file({n: v.detach().half().cpu().contiguous() for n, v in model.state_dict().items()}, str(out / "model.safetensors"))
    model.encoder.config.save_pretrained(out / "encoder")
    tokenizer.save_pretrained(out / "tokenizer")
    with open(out / "rl_agent_config.json", "w") as fh:
        json.dump(cfg, fh, indent=2)
    with open(out / "checkpoint_meta.json", "w") as fh:
        json.dump({"epoch": args.epochs, "final": True}, fh, indent=2)


def score(model_dir, qid, question, rows, threshold, device):
    agent = laya.load(str(model_dir), device=device)
    n = ok = sure = sure_ok = 0
    misses = {}
    for r in rows:
        ans = agent.predict(r["state"], {qid: question}, max_len=MAX_LEN)["answers"][qid]
        hit = ans["choice"] == r["category"]
        n += 1
        ok += hit
        if ans["answer_confidence"] >= threshold:
            sure += 1
            sure_ok += hit
        if not hit:
            key = "%s -> %s" % (r["category"], ans["choice"])
            misses[key] = misses.get(key, 0) + 1
    del agent
    return {
        "documents": n,
        "right": ok,
        "accuracy": round(ok / n, 4) if n else None,
        "applied_without_language_model": sure,
        "applied_and_right": sure_ok,
        "applied_accuracy": round(sure_ok / sure, 4) if sure else None,
        "most_common_misses": dict(sorted(misses.items(), key=lambda kv: -kv[1])[:10]),
    }


def main():
    ap = argparse.ArgumentParser(description="Retrain the category model on the firm's documents")
    ap.add_argument("--train", required=True, help="the training file from the Doc Tender tab")
    ap.add_argument("--out", required=True, help="an empty folder for the new model")
    ap.add_argument("--model-dir", default=os.environ.get("LAYA_MODEL_DIR", "/opt/laya/model"), help="the model the firm runs now")
    ap.add_argument("--question", default=None, help="category list (default: the model's own question.json)")
    ap.add_argument("--test-share", type=float, default=0.15, help="share of each category kept back to test")
    ap.add_argument("--corrected-weight", type=int, default=3, help="how many times a person-chosen category counts")
    ap.add_argument("--threshold", type=float, default=0.955, help="Category Model Confidence on the Doc Tender tab")
    ap.add_argument("--epochs", type=int, default=2)
    ap.add_argument("--micro-batch", type=int, default=2)
    ap.add_argument("--grad-accum", type=int, default=16)
    ap.add_argument("--encoder-lr", type=float, default=1.5e-5)
    ap.add_argument("--head-lr", type=float, default=6e-5)
    ap.add_argument("--device", choices=["auto", "cuda", "cpu"], default="auto")
    args = ap.parse_args()

    device = "cuda" if args.device in ("auto", "cuda") and torch.cuda.is_available() else "cpu"
    if args.device == "cuda" and device == "cpu":
        print("no graphics card is available; training on the processor", file=sys.stderr)
    out = Path(args.out)
    if out.exists() and any(out.iterdir()):
        sys.exit("%s is not empty; give a new folder" % out)

    qid, question = load_question(args.model_dir, args.question)
    rows, skipped = read_rows(args.train, set(question["criteria"]))
    if len(rows) < 50:
        sys.exit("only %d usable documents (%d skipped); retraining needs at least 50" % (len(rows), skipped))
    train_rows, test_rows = split(rows, args.test_share)
    tokenizer = AutoTokenizer.from_pretrained(Path(args.model_dir) / "tokenizer")
    items = []
    for r in train_rows:
        it = item(tokenizer, question, r["state"], r["category"])
        if it is None:
            continue
        items.extend([it] * (max(1, args.corrected_weight) if r.get("corrected") else 1))
    print("%d documents: %d to train on, %d to test; %d skipped" % (len(rows), len(train_rows), len(test_rows), skipped), flush=True)

    finetune(args, args.model_dir, out, items, device)
    for name in ("question.json",):
        src = Path(args.model_dir) / name
        if not src.exists() and args.question:
            src = Path(args.question)
        if src.exists():
            shutil.copy(src, out / "question.json")
    if not (out / "question.json").exists():
        with open(out / "question.json", "w") as fh:
            json.dump({qid: question}, fh, indent=1)

    print("scoring the current model and the new one on %d test documents" % len(test_rows), flush=True)
    report = {
        "test_documents": len(test_rows),
        "threshold": args.threshold,
        "current": score(args.model_dir, qid, question, test_rows, args.threshold, device),
        "new": score(out, qid, question, test_rows, args.threshold, device),
    }
    cur, new = report["current"], report["new"]
    # Better: no worse on the picks it makes alone, and either more right overall or as
    # many right while settling more documents without the language model.
    na, ca = new["accuracy"] or 0, cur["accuracy"] or 0
    better = (new["applied_accuracy"] or 0) >= (cur["applied_accuracy"] or 0) and (
        na > ca or (na == ca and new["applied_without_language_model"] > cur["applied_without_language_model"]))
    report["new_is_better"] = better
    with open(out / "report.json", "w") as fh:
        json.dump(report, fh, indent=2)
    # The service runs as its own user, so the new model must be readable by others.
    for p in [out, *out.rglob("*")]:
        p.chmod(0o755 if p.is_dir() else 0o644)
    print(json.dumps(report, indent=2))
    print("The new model is %s. Report: %s" % ("better on the test set" if better else "NOT better; keep the current one", out / "report.json"))


if __name__ == "__main__":
    main()
