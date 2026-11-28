# Streaming LLM starter (vLLM, GPU)

Serves a small open model (Qwen2.5-0.5B-Instruct at a pinned revision) with vLLM's
OpenAI-compatible API. Each streaming request is one session: Semaphore admits it, pins it to a
GPU worker, streams the tokens back unchanged, and meters it from first token to end.

There is no Dockerfile: the app runs the pinned public vLLM image. Your weights live in
`./weights` and are uploaded once; unchanged files are not sent again.

## 1. Fetch the weights

```sh
./fetch-weights.sh
```

It downloads the pinned model revision into `./weights` (about 1 GB). It needs Python with
`huggingface_hub` (`pip install huggingface_hub`).

## 2. Deploy

```sh
sema-app deploy
```

`deploy` lists every file in `./weights` with its size and SHA-256 in `app.json`, uploads them,
deploys to a GPU worker, and waits until the app is live. The first start loads the model, which
takes a few minutes.

## 3. Send a request

```sh
./request.sh
```

It runs `sema-app connect` with a completion request: Semaphore admits one session, the tokens
print as they arrive, and the timings (first token, total) print at the end. Use
`sema-app connect --body @my-request.json` to send your own request.

To change the GPU, edit `gpu` in `app.json`. To serve another model, replace `./weights` with its
files and deploy again; `app.json` is updated for you.
