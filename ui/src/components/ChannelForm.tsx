import { type FormEvent, useState } from "react";
import { type AlertChannel, type AlertKind, type ChannelChange, type ChannelType, useSaveChannel } from "@/api/alerts";
import { useTeams } from "@/api/teamQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Step } from "@/components/SidePanel";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

export const typeNames: Record<string, string> = {
  slack: "Slack",
  email: "Email",
  pagerduty: "PagerDuty",
  teams: "Microsoft Teams",
  webhook: "Webhook",
};

const types: { type: ChannelType; does: string }[] = [
  { type: "slack", does: "Posts to a Slack incoming webhook." },
  { type: "email", does: "Sends through your mail server." },
  { type: "pagerduty", does: "Opens an incident and closes it when the problem ends." },
  { type: "teams", does: "Posts a card to a Teams Workflows webhook." },
  { type: "webhook", does: "Posts signed JSON to your own service." },
];

export const kindNames: Record<AlertKind, string> = {
  budget: "Budget at 50%, 80% or 100%",
  model_watch: "Model removed or retiring",
  security_finding: "Security finding",
  skill_run: "Skill run finished",
  provider_down: "Provider down",
  error_rate: "Many server errors",
  policy_request: "Policy request waiting",
  benchmark_finished: "Benchmark finished",
  commitment: "Provider commitment or credit",
};

/** PagerDuty takes only alerts that end. */
const ending: AlertKind[] = ["budget", "model_watch", "security_finding", "provider_down", "error_rate", "policy_request", "commitment"];

const stored = "Stored. Type to replace.";

function Field(props: {
  id: string;
  label: string;
  value: string;
  onChange: (v: string) => void;
  secret?: boolean;
  placeholder?: string;
}) {
  return (
    <div className="space-y-1">
      <Label htmlFor={props.id}>{props.label}</Label>
      <Input
        id={props.id}
        type={props.secret ? "password" : "text"}
        autoComplete={props.secret ? "new-password" : "off"}
        placeholder={props.placeholder}
        value={props.value}
        onChange={(e) => props.onChange(e.target.value)}
      />
    </div>
  );
}

/** ChannelForm adds an alert channel, or edits one. Stored secrets are never shown. */
export function ChannelForm({
  channel,
  onDone,
}: {
  channel?: AlertChannel;
  onDone: (saved: { signing_secret?: string }) => void;
}) {
  const teams = useTeams();
  const save = useSaveChannel();
  const [type, setType] = useState<ChannelType | undefined>(channel?.type as ChannelType | undefined);
  const [name, setName] = useState(channel?.name ?? "");
  const [url, setUrl] = useState("");
  const [routingKey, setRoutingKey] = useState("");
  const [region, setRegion] = useState<"us" | "eu">(channel?.region === "eu" ? "eu" : "us");
  const [address, setAddress] = useState(channel?.address ?? "");
  const [username, setUsername] = useState(channel?.username ?? "");
  const [password, setPassword] = useState("");
  const [from, setFrom] = useState(channel?.from ?? "");
  const [to, setTo] = useState((channel?.to ?? []).join(", "));
  const [kinds, setKinds] = useState<AlertKind[]>(channel?.kinds ?? []);
  const [teamIds, setTeamIds] = useState<string[]>(channel?.team_ids ?? []);

  const has = (secret: string) => channel?.secrets_set.includes(secret);
  const toggle = <T,>(list: T[], v: T) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);
  const offered = (Object.keys(kindNames) as AlertKind[]).filter((k) => type !== "pagerduty" || ending.includes(k));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!type) return;
    const change: ChannelChange = { name, kinds, team_ids: teamIds };
    if (type === "slack" || type === "teams" || type === "webhook") {
      if (url) change.url = url;
    } else if (type === "pagerduty") {
      change.region = region;
      if (routingKey) change.routing_key = routingKey;
    } else {
      Object.assign(change, { address, username, from, to: to.split(",").map((v) => v.trim()).filter(Boolean) });
      if (password) change.password = password;
    }
    const saved = await save.mutateAsync(
      channel ? { id: channel.id, change } : { create: { ...change, type, name, kinds } },
    );
    onDone(saved);
  };

  return (
    <form aria-label={channel ? "Edit channel" : "New channel"} className="space-y-6" onSubmit={(e) => void submit(e).catch(() => {})}>
      {!channel && (
        <Step n={1} title="Pick where alerts go">
          <div className="grid gap-2 sm:grid-cols-2">
            {types.map((t) => (
              <button
                key={t.type}
                type="button"
                aria-pressed={type === t.type}
                className={`card space-y-1 text-left ${type === t.type ? "border-accent bg-accent-soft" : ""}`}
                onClick={() => {
                  setType(t.type);
                  if (t.type === "pagerduty") setKinds(kinds.filter((k) => ending.includes(k)));
                }}
              >
                <span className="block text-sm font-semibold">{typeNames[t.type]}</span>
                <span className="block text-xs text-muted">{t.does}</span>
              </button>
            ))}
          </div>
        </Step>
      )}
      {type && (
        <>
          <Step n={2} title="Fill in the details">
            <Field id="channel-name" label="Name" value={name} onChange={setName} />
            {(type === "slack" || type === "teams" || type === "webhook") && (
              <>
                <Field
                  id="channel-url"
                  label="Web address"
                  secret
                  value={url}
                  onChange={setUrl}
                  placeholder={has("url") ? stored : "https://"}
                />
                {channel?.host && <p className="text-xs text-muted">Sends to {channel.host}.</p>}
              </>
            )}
            {type === "pagerduty" && (
              <>
                <div className="space-y-1">
                  <Label htmlFor="channel-region">Region</Label>
                  <Select id="channel-region" value={region} onChange={(e) => setRegion(e.target.value === "eu" ? "eu" : "us")}>
                    <option value="us">US</option>
                    <option value="eu">EU</option>
                  </Select>
                </div>
                <Field
                  id="channel-routing"
                  label="Routing key"
                  secret
                  value={routingKey}
                  onChange={setRoutingKey}
                  placeholder={has("routing_key") ? stored : undefined}
                />
              </>
            )}
            {type === "email" && (
              <>
                <Field id="channel-address" label="Mail server (host:port)" value={address} onChange={setAddress} />
                <Field id="channel-username" label="User name (optional)" value={username} onChange={setUsername} />
                <Field
                  id="channel-password"
                  label="Password"
                  secret
                  value={password}
                  onChange={setPassword}
                  placeholder={has("password") ? stored : undefined}
                />
                <Field id="channel-from" label="From" value={from} onChange={setFrom} />
                <Field id="channel-to" label="To (commas between addresses)" value={to} onChange={setTo} />
              </>
            )}
          </Step>
          <Step n={3} title="Choose alerts">
            <div className="space-y-1">
              {offered.map((k) => (
                <label key={k} className="flex items-center gap-2 text-sm">
                  <input type="checkbox" checked={kinds.includes(k)} onChange={() => setKinds(toggle(kinds, k))} />
                  {kindNames[k]}
                </label>
              ))}
            </div>
          </Step>
          <Step n={4} title="Choose teams">
            <p className="text-xs text-muted">
              Pick none to get alerts for everything no other channel claims. A team's alerts go only to the channels that name it.
            </p>
            <div className="space-y-1">
              {(teams.data ?? []).map((t) => (
                <label key={t.id} className="flex items-center gap-2 text-sm">
                  <input type="checkbox" checked={teamIds.includes(t.id)} onChange={() => setTeamIds(toggle(teamIds, t.id))} />
                  {t.name}
                </label>
              ))}
            </div>
          </Step>
          <ErrorNotice error={save.error ?? teams.error} />
          <Button type="submit" disabled={save.isPending}>
            {channel ? "Save" : "Add channel"}
          </Button>
        </>
      )}
    </form>
  );
}
