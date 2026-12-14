import { useEffect, useRef, useState } from "react";
import { Link } from "react-router";
import { ApiError } from "../api/client";
import { requestSpeech, useRefreshBilling } from "../api/modelHooks";
import type { ModelEntry } from "../api/schemas";
import { estimateMicros, formatUsd, PcmDecoder, peaks } from "../lib/modelapi";
import { formatLatency } from "../lib/format";
import { Bars } from "./Bars";
import { Icon } from "./Icon";
import { Card, errorText, Notice } from "./ui";

const BUCKETS = 96;
const DEFAULT_TEXT = "Welcome to Semafore. This voice is generated as you listen, one chunk at a time.";

interface Run {
  readonly firstAudioMs: number | null;
  readonly totalMs: number | null;
  readonly samples: number;
  readonly levels: readonly number[];
}
const IDLE: Run = { firstAudioMs: null, totalMs: null, samples: 0, levels: [] };

/** Plays decoded chunks back to back as they arrive, and reports how far playback has got. */
class StreamPlayer {
  private readonly ctx: AudioContext;
  private next = 0;
  private start = -1;
  private scheduled = 0;

  constructor(private readonly rate: number) {
    this.ctx = new AudioContext({ sampleRate: rate });
  }

  play(samples: Float32Array): void {
    if (samples.length === 0) return;
    const buffer = this.ctx.createBuffer(1, samples.length, this.rate);
    buffer.copyToChannel(new Float32Array(samples), 0);
    const source = this.ctx.createBufferSource();
    source.buffer = buffer;
    source.connect(this.ctx.destination);
    const at = Math.max(this.next, this.ctx.currentTime + 0.03);
    if (this.start < 0) this.start = at;
    source.start(at);
    this.next = at + buffer.duration;
    this.scheduled += buffer.duration;
  }

  /** Played share of what has been scheduled so far, 0..1. */
  progress(): number {
    if (this.start < 0 || this.scheduled === 0) return 0;
    return Math.min(1, Math.max(0, (this.ctx.currentTime - this.start) / this.scheduled));
  }

  close(): void {
    void this.ctx.close();
  }
}

export function Playground({ orgId, model, credit }: { orgId: string; model: ModelEntry; credit: number | undefined }) {
  const [text, setText] = useState(DEFAULT_TEXT);
  const [voice, setVoice] = useState(model.voices[0]?.id ?? "");
  const [language, setLanguage] = useState(model.languages[0] ?? "");
  const [run, setRun] = useState<Run>(IDLE);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [progress, setProgress] = useState(0);
  const abort = useRef<AbortController | null>(null);
  const player = useRef<StreamPlayer | null>(null);
  const refreshBilling = useRefreshBilling(orgId);
  const rate = model.sample_rate_hz ?? 24_000;
  const max = model.max_input_characters ?? 4096;
  const chars = text.trim().length;
  const estimate = estimateMicros(model, chars);

  useEffect(() => {
    let frame = 0;
    const tick = (): void => {
      if (player.current) setProgress(player.current.progress());
      frame = requestAnimationFrame(tick);
    };
    frame = requestAnimationFrame(tick);
    return () => {
      cancelAnimationFrame(frame);
      abort.current?.abort();
      player.current?.close();
    };
  }, []);

  const stop = (): void => {
    abort.current?.abort();
    player.current?.close();
    player.current = null;
    setProgress(0);
  };

  async function generate(): Promise<void> {
    stop();
    const controller = new AbortController();
    abort.current = controller;
    player.current = new StreamPlayer(rate);
    setBusy(true);
    setError(null);
    setRun(IDLE);
    const began = performance.now();
    const decoder = new PcmDecoder();
    let all = new Float32Array(0);
    let firstAudioMs: number | null = null;
    try {
      const response = await requestSpeech(orgId, model.id, { input: text.trim(), voice, language: language || undefined }, controller.signal);
      const reader = response.body!.getReader();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        const samples = decoder.push(value);
        if (samples.length === 0) continue;
        firstAudioMs ??= performance.now() - began;
        player.current?.play(samples);
        const grown = new Float32Array(all.length + samples.length);
        grown.set(all);
        grown.set(samples, all.length);
        all = grown;
        setRun({ firstAudioMs, totalMs: null, samples: all.length, levels: peaks(all, BUCKETS) });
      }
      setRun({ firstAudioMs, totalMs: performance.now() - began, samples: all.length, levels: peaks(all, BUCKETS) });
    } catch (cause) {
      if (!(cause instanceof DOMException && cause.name === "AbortError")) setError(cause);
    } finally {
      setBusy(false);
      refreshBilling();
    }
  }

  const audioSeconds = run.samples / rate;
  const realtime = run.totalMs !== null && run.totalMs > 0 ? audioSeconds / (run.totalMs / 1000) : null;
  const refused = error instanceof ApiError && error.kind === "payment_required";
  const levels = run.levels.length > 0 ? run.levels.map((l) => Math.round(l * 100)) : new Array<number>(BUCKETS).fill(4);

  return (
    <Card title="Try it" note={credit === undefined ? undefined : `${formatUsd(credit)} credit`} flush>
      <div className="card-body">
        <label className="field">
          <span>Text</span>
          <textarea className="input" rows={4} maxLength={max} value={text} onChange={(e) => setText(e.target.value)} />
        </label>
        <div className="play-form">
          {model.voices.length > 0 && (
            <label className="field">
              <span>Voice</span>
              <select className="select" value={voice} onChange={(e) => setVoice(e.target.value)}>
                {model.voices.map((v) => (
                  <option key={v.id} value={v.id}>
                    {v.name}
                  </option>
                ))}
              </select>
            </label>
          )}
          {model.languages.length > 0 && (
            <label className="field">
              <span>Language</span>
              <select className="select" value={language} onChange={(e) => setLanguage(e.target.value)}>
                {model.languages.map((l) => (
                  <option key={l}>{l}</option>
                ))}
              </select>
            </label>
          )}
        </div>
        <div className="play-actions">
          <span className="card-note num">
            Charged to your credit · {chars.toLocaleString("en-US")} of {max.toLocaleString("en-US")} characters
            {estimate !== null && ` ≈ ${formatUsd(estimate)}`}
          </span>
          {busy ? (
            <button type="button" className="btn" onClick={stop}>
              <Icon name="stop" size={14} /> Stop
            </button>
          ) : (
            <button type="button" className="btn btn-primary" disabled={chars === 0 || model.status !== "live"} onClick={() => void generate()}>
              <Icon name="play" size={14} /> Generate
            </button>
          )}
        </div>
        {error !== null && (
          <div style={{ marginTop: 14 }}>
            <Notice tone={refused ? "warn" : "bad"}>
              {errorText(error)}
              {refused && (
                <>
                  {" "}
                  <Link to={`/${orgId}/billing`}>Add credit or raise your limit</Link>.
                </>
              )}
            </Notice>
          </div>
        )}
        <div className="play-wave">
          <Bars heights={levels} dimFrom={run.levels.length > 0 ? Math.round(progress * BUCKETS) : undefined} />
          {run.samples > 0 && <span className="playhead" style={{ left: `${(progress * 100).toFixed(2)}%` }} />}
        </div>
      </div>
      <div className="stats4">
        <div>
          <b className="num">{run.firstAudioMs === null ? "—" : formatLatency(run.firstAudioMs)}</b>first audio
        </div>
        <div>
          <b className="num">{run.samples === 0 ? "—" : `${audioSeconds.toFixed(1)} s`}</b>audio
        </div>
        <div>
          <b className="num">{run.totalMs === null ? "—" : formatLatency(run.totalMs)}</b>generation time
        </div>
        <div>
          <b className="num">{realtime === null ? "—" : `${realtime.toFixed(1)}×`}</b>realtime
        </div>
      </div>
    </Card>
  );
}
