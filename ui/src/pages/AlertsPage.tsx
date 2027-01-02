import { useState } from "react";
import {
  type AlertChannel,
  type DeliveryStatus,
  useAlertChannels,
  useAlertHistory,
  useDeleteChannel,
  useNewSigningSecret,
  useSaveChannel,
  useTestChannel,
} from "@/api/alerts";
import { useTeams } from "@/api/teamQueries";
import { ChannelForm, kindNames, typeNames } from "@/components/ChannelForm";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { EmptyState } from "@/components/EmptyState";
import { ErrorNotice } from "@/components/ErrorNotice";
import { FilterBox } from "@/components/FilterBar";
import { PageHeader } from "@/components/PageHeader";
import { SecretOnce } from "@/components/SecretOnce";
import { SidePanel } from "@/components/SidePanel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const kindName = (k: string) => kindNames[k as keyof typeof kindNames] ?? k;
const statusTone = { sent: "green", failed: "red", pending: "gray" } as const;
const when = (t: string) => new Date(t).toLocaleString();

function Row({
  channel,
  teams,
  onEdit,
  onDelete,
  onSecret,
}: {
  channel: AlertChannel;
  teams: Map<string, string>;
  onEdit: () => void;
  onDelete: () => void;
  onSecret: (secret: string) => void;
}) {
  const test = useTestChannel();
  const save = useSaveChannel();
  const rotate = useNewSigningSecret();
  const [asking, setAsking] = useState(false);
  const name = channel.server ? `${typeNames[channel.type]} (server)` : channel.name;
  const last = channel.last_result;
  const newSecret = async () => {
    const saved = await rotate.mutateAsync(channel.id);
    if (saved.signing_secret) onSecret(saved.signing_secret);
  };
  return (
    <TR>
      <TD>
        <span className="mr-1">{channel.server ? typeNames[channel.type] : channel.name}</span>
        {channel.server && <Badge>Set on the server</Badge>}
        {!channel.enabled && <Badge>Paused</Badge>}
      </TD>
      <TD>{typeNames[channel.type]}</TD>
      <TD>{channel.kinds.map(kindName).join(", ")}</TD>
      <TD>
        {channel.team_ids.length === 0 ? "No particular team" : channel.team_ids.map((id) => teams.get(id) ?? id).join(", ")}
      </TD>
      <TD>
        {last ? (
          <>
            <Badge tone={statusTone[last.status as keyof typeof statusTone]}>{last.status}</Badge>{" "}
            <span className="text-xs text-muted">{last.error}</span>
          </>
        ) : (
          <span className="text-muted">Nothing sent yet</span>
        )}
      </TD>
      <TD>
        {!channel.server && (
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" size="sm" aria-label={`Test ${name}`} disabled={test.isPending} onClick={() => test.mutate(channel.id)}>
              Test
            </Button>
            <Button variant="outline" size="sm" aria-label={`Edit ${name}`} onClick={onEdit}>
              Edit
            </Button>
            <Button
              variant="outline"
              size="sm"
              aria-label={`${channel.enabled ? "Pause" : "Resume"} ${name}`}
              disabled={save.isPending}
              onClick={() => save.mutate({ id: channel.id, change: { enabled: !channel.enabled } })}
            >
              {channel.enabled ? "Pause" : "Resume"}
            </Button>
            {channel.type === "webhook" && (
              <Button variant="outline" size="sm" aria-label={`New signing secret for ${name}`} onClick={() => setAsking(true)}>
                New signing secret
              </Button>
            )}
            <Button variant="outline" size="sm" aria-label={`Delete ${name}`} onClick={onDelete}>
              Delete
            </Button>
            {test.data && (
              <span role="status" className={test.data.ok ? "text-sm text-success" : "text-sm text-danger"}>
                {test.data.ok ? "Test message sent." : `Test failed: ${test.data.error}`}
              </span>
            )}
            <ErrorNotice error={test.error ?? save.error ?? rotate.error} />
            <ConfirmDialog
              open={asking}
              title={`Make a new signing secret for ${name}?`}
              description="The old one stops working at once. Update your service with the new one."
              confirmLabel="Make new secret"
              pending={rotate.isPending}
              onCancel={() => setAsking(false)}
              onConfirm={() => void newSecret().catch(() => {}).finally(() => setAsking(false))}
            />
          </div>
        )}
      </TD>
    </TR>
  );
}

function History() {
  const [status, setStatus] = useState<DeliveryStatus>("");
  const q = useAlertHistory(status);
  const rows = q.data?.pages.flatMap((p) => p.data) ?? [];
  return (
    <>
      <FilterBox>
        <Label htmlFor="delivery-status">Show</Label>
        <Select id="delivery-status" className="w-40" value={status} onChange={(e) => setStatus(e.target.value as DeliveryStatus)}>
          <option value="">all</option>
          <option value="sent">sent</option>
          <option value="pending">pending</option>
          <option value="failed">failed</option>
        </Select>
      </FilterBox>
      <ErrorNotice error={q.error} />
      {q.data && rows.length === 0 ? (
        <EmptyState title="No alerts here yet." />
      ) : (
        <Table>
          <THead>
            <TR>
              <TH>Time</TH>
              <TH>Alert</TH>
              <TH>Channel</TH>
              <TH>Status</TH>
              <TH>Attempts</TH>
              <TH>Next try</TH>
              <TH>Reason</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((d) => (
              <TR key={d.id}>
                <TD className="whitespace-nowrap">{when(d.created_at)}</TD>
                <TD>
                  <span className="mr-1">{d.title}</span>
                  {d.phase === "resolved" && <Badge tone="green">ended</Badge>}
                  <span className="block text-xs text-muted">{kindName(d.kind)}</span>
                </TD>
                <TD>{d.channel_name}</TD>
                <TD>
                  <Badge tone={statusTone[d.status]}>{d.status}</Badge>
                </TD>
                <TD>{d.attempts}</TD>
                <TD className="whitespace-nowrap">{d.next_at ? when(d.next_at) : ""}</TD>
                <TD>{d.error}</TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      {q.hasNextPage && (
        <Button variant="outline" onClick={() => void q.fetchNextPage()}>
          Show more
        </Button>
      )}
    </>
  );
}

/** What is open in the side panel. */
type Open = { channel?: AlertChannel } | null;

/** AlertsPage is where alert channels are set up and deliveries are read. */
export function AlertsPage() {
  const [tab, setTab] = useState<"channels" | "history">("channels");
  const channels = useAlertChannels();
  const teams = useTeams();
  const remove = useDeleteChannel();
  const [open, setOpen] = useState<Open>(null);
  const [deleting, setDeleting] = useState<AlertChannel | null>(null);
  const [secret, setSecret] = useState("");
  const names = new Map((teams.data ?? []).map((t) => [t.id, t.name]));

  return (
    <section className="space-y-4">
      <PageHeader
        title="Alerts"
        purpose="Where the gateway tells you about budgets, providers, models, findings and finished work."
        action={<Button onClick={() => setOpen({})}>Add channel</Button>}
      />
      <div className="flex gap-2">
        {(["channels", "history"] as const).map((t) => (
          <Button key={t} variant={tab === t ? "default" : "outline"} size="sm" aria-pressed={tab === t} onClick={() => setTab(t)}>
            {t === "channels" ? "Channels" : "History"}
          </Button>
        ))}
      </div>
      <ErrorNotice error={channels.error} />
      {tab === "history" && <History />}
      {tab === "channels" && channels.data && channels.data.length === 0 && (
        <EmptyState title="No channels yet." action={<Button variant="outline" onClick={() => setOpen({})}>Add a channel</Button>}>
          Nothing is sent until a channel is added.
        </EmptyState>
      )}
      {tab === "channels" && channels.data && channels.data.length > 0 && (
        <Table>
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>Type</TH>
              <TH>What it gets</TH>
              <TH>Teams</TH>
              <TH>Last result</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {channels.data.map((c) => (
              <Row
                key={c.id}
                channel={c}
                teams={names}
                onEdit={() => setOpen({ channel: c })}
                onDelete={() => setDeleting(c)}
                onSecret={setSecret}
              />
            ))}
          </TBody>
        </Table>
      )}
      <SidePanel
        open={open !== null}
        onOpenChange={(o) => !o && setOpen(null)}
        title={open?.channel ? `Edit ${open.channel.name}` : "Add channel"}
        wide
      >
        {open && (
          <ChannelForm
            key={open.channel?.id ?? "new"}
            channel={open.channel}
            onDone={(saved) => {
              setOpen(null);
              if (saved.signing_secret) setSecret(saved.signing_secret);
            }}
          />
        )}
      </SidePanel>
      <ConfirmDialog
        open={deleting !== null}
        title={`Delete ${deleting?.name ?? ""}?`}
        description="No more alerts go to it. Its history is kept."
        pending={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id, { onSettled: () => setDeleting(null) })}
      />
      <ErrorNotice error={remove.error} />
      {secret && (
        <SecretOnce
          secret={secret}
          title="Signing secret"
          note="Copy it now. It will not be shown again. Your service uses it to check that a message came from this gateway."
          label="Secret value"
          onClose={() => setSecret("")}
        />
      )}
    </section>
  );
}
