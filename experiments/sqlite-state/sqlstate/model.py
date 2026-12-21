"""Synthetic records shaped like requestRecord/workerRecord/deliveryBundle.

Only the fields the persistence seam needs are modelled. Unknown fields must
survive a round trip (forward compatibility), so records stay plain dicts.
"""
import json
import random


def worker_record(worker_id, owner="owner_A", request_ids=(), latest=None, **extra):
    worker = {"id": worker_id, "status": "ready", "worktree": f"/synthetic/{worker_id}",
              "request_ids": list(request_ids), "latest_request_id": latest or (request_ids[-1] if request_ids else ""),
              "session": f"session-{worker_id}"}
    worker.update(extra)
    return {"worker": worker, "worker_owner": owner}


def request_record(request_id, worker_id, status="finished", reply="", delivered=False, **extra):
    request = {"request_id": request_id, "worker_id": worker_id, "status": status, "reply": reply}
    request.update(extra)
    return {"request": request, "delivered": delivered}


def bundle_record(bundle_id, owner, results, sequence, single=False, scope="", questions=(), content=None):
    return {"id": bundle_id, "owner": owner, "scope": scope, "single": single, "sequence": sequence,
            "created_at": "2026-12-21T10:00:00Z", "results": list(results), "questions": list(questions),
            "content": content if content is not None else [{"request_id": r} for r in results]}


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"))


def synthetic_history(workers, requests_per_worker, reply_bytes, seed=1, owners=4):
    """Yields (worker, [request]) with a deterministic reply text. Reply sizes
    vary between 1/4 and 7/4 of reply_bytes, which gives a long tail."""
    rng = random.Random(seed)
    alphabet = "abcdefghijklmnopqrstuvwxyz \n"
    for w in range(workers):
        worker_id = f"worker_{w:05d}"
        ids = [f"request_{w:05d}_{r:04d}" for r in range(requests_per_worker)]
        requests = []
        for i, request_id in enumerate(ids):
            size = max(16, int(reply_bytes * (0.25 + 1.5 * rng.random())))
            reply = "".join(rng.choices(alphabet, k=min(size, 4096))) * max(1, size // 4096)
            requests.append(request_record(request_id, worker_id, reply=reply, delivered=i < requests_per_worker - 1,
                                           seq=w * requests_per_worker + i))
        yield worker_record(worker_id, owner=f"owner_{w % owners}", request_ids=ids), requests
