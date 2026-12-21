"""What recovery can still check after a restart: the records against the
checkouts git knows. A database transaction never covers git or a process."""
import subprocess


def git_worktrees(repo, env):
    out = subprocess.run(["git", "-C", repo, "worktree", "list", "--porcelain"], check=True, capture_output=True, text=True, env=env).stdout
    return sorted(line.split(" ", 1)[1] for line in out.splitlines() if line.startswith("worktree ") and line.split(" ", 1)[1] != repo)


def reconcile(store, repo, env):
    """Returns (records without a checkout, checkouts without a record)."""
    workers, _, _ = store.load_all()
    recorded = {w["worker"]["worktree"] for w in workers.values() if w["worker"].get("worktree")}
    on_disk = set(git_worktrees(repo, env))
    return sorted(recorded - on_disk), sorted(on_disk - recorded)
