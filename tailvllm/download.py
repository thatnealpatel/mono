"""Download a pinned Hub snapshot into tailvllm's RAM-backed model directory."""

import os
import sys
from concurrent.futures import ThreadPoolExecutor, as_completed
from itertools import count
from pathlib import Path

os.environ.setdefault("HF_XET_HIGH_PERFORMANCE", "1")

from huggingface_hub import get_hf_file_metadata, hf_hub_download, hf_hub_url
from huggingface_hub.file_download import http_get, xet_get
from huggingface_hub.utils import build_hf_headers

repo, revision, directory, *names = sys.argv[1:]
headers = build_hf_headers()


def download(name, fd):
    if fd is None:
        hf_hub_download(repo, name, revision=revision, local_dir=directory)
        return

    # hf_hub_download would rename a temporary file over the shard symlink.
    path = Path(f"/proc/self/fd/{fd}")
    url = hf_hub_url(repo, name, revision=revision)
    meta = get_hf_file_metadata(url, headers=headers)
    if meta.xet_file_data is not None:
        xet_get(
            incomplete_path=path,
            xet_file_data=meta.xet_file_data,
            headers=headers,
            expected_size=meta.size,
            displayed_filename=name,
        )
    else:
        with path.open("wb") as out:
            http_get(url, out, headers=headers, expected_size=meta.size, displayed_filename=name)
    size = os.fstat(fd).st_size
    if size != meta.size:
        raise OSError(f"{name}: got {size} bytes, expected {meta.size}")
    print(f"tailvllm: loaded {name} ({size} bytes)", flush=True)


fds = count(3)  # exec.Cmd.ExtraFiles
pool = ThreadPoolExecutor(max_workers=8)
try:
    tasks = []
    for name in names:
        fd = next(fds) if name.endswith(".safetensors") else None
        tasks.append(pool.submit(download, name, fd))
    for task in as_completed(tasks):
        task.result()
finally:
    pool.shutdown(cancel_futures=True)
