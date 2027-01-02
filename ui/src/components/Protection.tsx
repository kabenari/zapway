import { Link } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import {
  type ProtectMode,
  useExemptKey,
  useKeyProtection,
  useProtection,
  usePutProtection,
  useResumeKey,
  useSwitchTraffic,
} from "@/api/protect";
import { useMe } from "@/api/queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const when = (iso: string) => new Date(iso).toLocaleString();

// The stop and the start both need the word typed.
function TrafficDialog({ word, onClose }: { word: "STOP" | "START"; onClose: () => void }) {
  const traffic = useSwitchTraffic();
  const [typed, setTyped] = useState("");
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (typed === word) traffic.mutate(word, { onSuccess: onClose });
  };
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogTitle>{word === "STOP" ? "Stop all model traffic?" : "Let model traffic through again?"}</DialogTitle>
        <DialogDescription>
          {word === "STOP"
            ? "Every model call through this gateway is refused, on every replica, until an admin starts it again. This admin UI keeps working."
            : "Model calls are accepted again. Paused keys stay paused."}
        </DialogDescription>
        <form noValidate onSubmit={submit} className="space-y-3">
          <div className="space-y-1">
            <Label htmlFor="traffic-word">Type {word} to confirm</Label>
            <Input id="traffic-word" autoComplete="off" value={typed} onChange={(e) => setTyped(e.target.value)} />
          </div>
          <ErrorNotice error={traffic.error} />
          <div className="flex justify-end gap-2">
            <Button type="button" variant="outline" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" variant={word === "STOP" ? "destructive" : "default"} disabled={typed !== word || traffic.isPending}>
              {word === "STOP" ? "Stop traffic" : "Start traffic"}
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** Protection is the auto-protect switch, what it did, and the emergency stop. */
export function Protection() {
  const q = useProtection();
  const put = usePutProtection();
  const resume = useResumeKey();
  const admin = useMe().data?.role === "admin";
  const [asking, setAsking] = useState<"STOP" | "START">();
  const s = q.data;
  return (
    <>
      <section aria-labelledby="protect-title" className="space-y-2">
        <h2 id="protect-title" className="text-lg font-semibold">
          Auto-protect
        </h2>
        <p className="max-w-2xl text-sm text-muted">
          Pauses a key that spends or calls far above its own normal and at the same time uses a new model or calls from a
          new network. Fixed rules, no AI. Record only shows what would have been paused and changes nothing.
        </p>
        <ErrorNotice error={q.error ?? put.error ?? resume.error} />
        {s && (
          <>
            {!s.available && <p className="text-sm">It needs the security checks, which are turned off on this gateway.</p>}
            <div className="flex items-center gap-2">
              <Label htmlFor="protect-mode">Mode</Label>
              <Select
                id="protect-mode"
                className="w-48"
                value={s.mode}
                disabled={!admin || put.isPending}
                onChange={(e) => put.mutate(e.target.value as ProtectMode)}
              >
                <option value="off">off</option>
                <option value="record">record only</option>
                <option value="on">on</option>
              </Select>
            </div>
            <ul aria-label="Keys auto-protect acted on" className="space-y-1 text-sm">
              {s.keys.map((k) => (
                <li key={k.key_id} className="flex flex-wrap items-center gap-2">
                  <Link to="/keys/$keyId" params={{ keyId: k.key_id }} className="underline">
                    {k.key_name}
                  </Link>
                  {k.paused_at ? (
                    <Badge tone="red">paused {when(k.paused_at)}</Badge>
                  ) : k.would_pause_at ? (
                    <Badge>would have been paused {when(k.would_pause_at)}</Badge>
                  ) : null}
                  {k.exempt && <Badge>exempt</Badge>}
                  <span className="text-muted">{k.reason}</span>
                  {k.paused_at && admin && (
                    <Button variant="outline" size="sm" disabled={resume.isPending} onClick={() => resume.mutate(k.key_id)}>
                      Resume {k.key_name}
                    </Button>
                  )}
                </li>
              ))}
            </ul>
          </>
        )}
      </section>
      <section aria-labelledby="stop-title" className="space-y-2">
        <h2 id="stop-title" className="text-lg font-semibold">
          Emergency stop
        </h2>
        {s?.stopped_at ? (
          <Alert>All model traffic has been stopped since {when(s.stopped_at)}.</Alert>
        ) : (
          <p className="text-sm text-muted">Refuses every model call through this gateway until an admin starts it again.</p>
        )}
        {s && admin && (
          <Button variant={s.stopped_at ? "default" : "destructive"} size="sm" onClick={() => setAsking(s.stopped_at ? "START" : "STOP")}>
            {s.stopped_at ? "Start model traffic" : "Stop all model traffic"}
          </Button>
        )}
        {asking && <TrafficDialog word={asking} onClose={() => setAsking(undefined)} />}
      </section>
    </>
  );
}

/** StoppedBanner tells admins and viewers, on every page, that traffic is stopped. */
export function StoppedBanner({ enabled }: { enabled: boolean }) {
  const q = useProtection(enabled);
  if (!q.data?.stopped_at) return null;
  return (
    <Alert>
      All model traffic is stopped.{" "}
      <Link to="/security" className="underline">
        Open Security
      </Link>
    </Alert>
  );
}

/** KeyProtection says whether a key is paused and why, and lets an admin resume or exempt it. */
export function KeyProtection({ keyId, admin }: { keyId: string; admin: boolean }) {
  const q = useKeyProtection(keyId);
  const resume = useResumeKey();
  const exempt = useExemptKey(keyId);
  const k = q.data;
  return (
    <section aria-labelledby="key-protect-title" className="space-y-2">
      <h2 id="key-protect-title" className="text-lg font-semibold">
        Auto-protect
      </h2>
      <ErrorNotice error={q.error ?? resume.error ?? exempt.error} />
      {k?.paused_at && (
        <Alert>
          This key was paused on {when(k.paused_at)}: {k.reason}. Its requests are refused until an admin resumes it.
        </Alert>
      )}
      {k && !k.paused_at && k.would_pause_at && (
        <p className="text-sm">
          Record only: it would have been paused on {when(k.would_pause_at)}: {k.reason}.
        </p>
      )}
      {k && !k.paused_at && !k.would_pause_at && <p className="text-sm text-muted">Nothing to report.</p>}
      {k && admin && (
        <div className="flex flex-wrap items-center gap-4">
          {k.paused_at && (
            <Button size="sm" disabled={resume.isPending} onClick={() => resume.mutate(keyId)}>
              Resume key
            </Button>
          )}
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={k.exempt} disabled={exempt.isPending} onChange={(e) => exempt.mutate(e.target.checked)} />
            Never pause this key
          </label>
        </div>
      )}
    </section>
  );
}
