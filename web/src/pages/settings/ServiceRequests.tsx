// Service requests (contracts/service-requests.md): the request types customers open from the
// portal, their forms as JSON, and the reference catalogs they are checked against. Admins only.
// Deliberately minimal: no visual form designer and no workflow builder.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Upload } from "lucide-react";
import { useRef, useState, type ChangeEvent } from "react";
import { useTranslation } from "react-i18next";
import { Section, SettingsPage } from "@/components/layout";
import { ListSkeleton } from "@/components/settings2/bits";
import { SettingsEmpty } from "@/components/settings2/SettingsEmpty";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { EmptyState } from "@/components/ui/empty";
import { Field, TextInput, Textarea } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { errorMessage } from "@/lib/api/client";
import { api } from "@/lib/api/endpoints";
import type { ServiceDefinition, ServiceDefinitionPatch } from "@/lib/api/types";
import { q, qk, upsertInList } from "@/lib/queries";
import { atLeast, useRole } from "@/lib/session";

const NONE = "__none";

export default function ServiceRequests() {
  const { t } = useTranslation("serviceRequests");
  const admin = atLeast(useRole(), "admin");
  const qc = useQueryClient();
  const defs = useQuery({ ...q.serviceDefinitions(), enabled: admin });
  const teams = useQuery({ ...q.teams(), enabled: admin });
  const catalogs = useQuery({ ...q.serviceCatalogs(), enabled: admin });
  const [editing, setEditing] = useState<ServiceDefinition | null>(null);
  const [notice, setNotice] = useState<{ ok: boolean; text: string } | null>(null);

  const patch = useMutation({
    mutationFn: ({ id, body }: { id: string; body: ServiceDefinitionPatch }) => api.serviceRequests.updateDefinition(id, body),
    onSuccess: (d) => {
      upsertInList(qc, qk.serviceDefinitions, d);
      setNotice(null);
    },
    onError: (e) => setNotice({ ok: false, text: errorMessage(e) }),
  });
  const set = (d: ServiceDefinition, body: ServiceDefinitionPatch) => patch.mutate({ id: d.id, body });

  if (!admin) return <EmptyState title={t("settings.adminOnly")} />;
  const rows = defs.data ?? [];
  const teamOptions = [{ value: NONE, label: t("types.noDepartment") }, ...(teams.data ?? []).map((x) => ({ value: x.id, label: x.name }))];

  return (
    <SettingsPage wide title={t("settings.title")} description={t("settings.description")}>
      {notice && (
        <p role={notice.ok ? "status" : "alert"} className={notice.ok ? "text-[12.5px] text-fg-2" : "text-[12.5px] text-danger-fg"}>
          {notice.text}
        </p>
      )}
      <Section
        flush
        title={t("types.title")}
        description={t("types.description")}
        actions={
          <ImportButton
            label={t("import.types")}
            onFile={async (json) => {
              const list = Array.isArray(json) ? json : (json as { definitions?: unknown[] })?.definitions;
              if (!Array.isArray(list)) throw new Error(t("import.invalidTypes"));
              const res = await api.serviceRequests.importDefinitions(list);
              void qc.invalidateQueries({ queryKey: qk.serviceDefinitions });
              return t("import.typesDone", { total: res.data.length });
            }}
            onDone={setNotice}
          />
        }
      >
        {defs.isLoading ? (
          <ListSkeleton rows={3} />
        ) : !rows.length ? (
          <SettingsEmpty art="settings" title={t("types.emptyTitle")} description={t("types.emptyBody")} className="min-h-[220px]" />
        ) : (
          <ul className="divide-y divide-line-soft">
            {rows.map((d) => (
              <li key={d.id} className="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3" data-testid="service-definition">
                <div className="min-w-[12rem] flex-1">
                  <div className="flex items-center gap-2 text-[13px] font-medium">
                    {d.name}
                    <span className="mono text-[11px] font-normal text-fg-3">{t("card.version", { n: d.version })}</span>
                  </div>
                  <div className="mono truncate text-[11.5px] text-fg-3">{d.slug}</div>
                </div>
                <label className="flex items-center gap-2 text-[12.5px] text-fg-2">
                  <Switch aria-label={`${t("types.active")}: ${d.name}`} checked={d.active} onCheckedChange={(v) => set(d, { active: v })} />
                  {t("types.active")}
                </label>
                <label className="flex items-center gap-2 text-[12.5px] text-fg-2">
                  <Switch aria-label={`${t("types.visible")}: ${d.name}`} checked={d.customer_visible} onCheckedChange={(v) => set(d, { customer_visible: v })} />
                  {t("types.visible")}
                </label>
                <Select
                  size="sm"
                  className="w-48"
                  aria-label={`${t("types.department")}: ${d.name}`}
                  value={d.team_id ?? NONE}
                  options={teamOptions}
                  onChange={(v) => set(d, { team_id: v === NONE ? "" : v })}
                />
                <Button size="sm" onClick={() => setEditing(d)}>
                  {t("types.edit")}
                </Button>
              </li>
            ))}
          </ul>
        )}
      </Section>

      <Section
        flush
        title={t("catalogs.title")}
        description={t("catalogs.description")}
        actions={
          <ImportButton
            label={t("import.catalog")}
            onFile={async (json) => {
              if (!json || typeof json !== "object" || Array.isArray(json)) throw new Error(t("import.invalidCatalog"));
              const c = await api.serviceRequests.importCatalog(json);
              void qc.invalidateQueries({ queryKey: qk.serviceCatalogs });
              return t("import.catalogDone", { key: c.key, version: c.version });
            }}
            onDone={setNotice}
          />
        }
      >
        {catalogs.isLoading ? (
          <ListSkeleton rows={2} />
        ) : !catalogs.data?.length ? (
          <SettingsEmpty art="settings" ghost={false} title={t("catalogs.emptyTitle")} description={t("catalogs.emptyBody")} className="min-h-[180px]" />
        ) : (
          <ul className="divide-y divide-line-soft">
            {catalogs.data.map((c) => (
              <li key={`${c.key}-${c.version}`} className="px-4 py-3" data-testid="service-catalog">
                <div className="flex flex-wrap items-baseline gap-2 text-[13px] font-medium">
                  {c.label}
                  <span className="mono text-[11.5px] font-normal text-fg-3">
                    {c.key} · {t("card.version", { n: c.version })}
                  </span>
                </div>
                <dl className="mt-1 flex flex-wrap gap-x-5 gap-y-0.5 text-[12px] text-fg-3">
                  {Object.entries(c.counts).map(([kind, n]) => (
                    <div key={kind} className="flex gap-1.5">
                      <dt>{kind}</dt>
                      <dd className="mono tabular-nums text-fg-2">{n}</dd>
                    </div>
                  ))}
                  {(c.provenance?.repository || c.provenance?.commit) && (
                    <div className="flex gap-1.5">
                      <dt>{t("catalogs.source")}</dt>
                      <dd className="mono text-fg-2">
                        {[c.provenance.repository, c.provenance.commit?.slice(0, 8)].filter(Boolean).join(" @ ")}
                      </dd>
                    </div>
                  )}
                </dl>
              </li>
            ))}
          </ul>
        )}
      </Section>

      <RevealGrants />

      {editing && <EditDialog def={editing} onClose={() => setEditing(null)} />}
    </SettingsPage>
  );
}

/** A JSON file picked from disk, read here and handed on; the result or the error is the notice. */
function ImportButton({ label, onFile, onDone }: { label: string; onFile: (json: unknown) => Promise<string>; onDone: (n: { ok: boolean; text: string }) => void }) {
  const { t } = useTranslation("serviceRequests");
  const ref = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  const pick = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = "";
    if (!file) return;
    setBusy(true);
    try {
      let json: unknown;
      try {
        json = JSON.parse(await file.text());
      } catch {
        throw new Error(t("import.invalidFile"));
      }
      onDone({ ok: true, text: await onFile(json) });
    } catch (err) {
      onDone({ ok: false, text: errorMessage(err) });
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <Button size="sm" icon={<Upload />} loading={busy} onClick={() => ref.current?.click()}>
        {label}
      </Button>
      <input ref={ref} type="file" accept=".json,application/json" hidden aria-label={label} onChange={(e) => void pick(e)} />
    </>
  );
}

function EditDialog({ def, onClose }: { def: ServiceDefinition; onClose: () => void }) {
  const { t } = useTranslation("serviceRequests");
  const qc = useQueryClient();
  const full = useQuery(q.serviceDefinition(def.id));
  const [name, setName] = useState(def.name);
  const [description, setDescription] = useState(def.description);
  const [schema, setSchema] = useState<string | null>(null);
  const [summary, setSummary] = useState("");
  const [error, setError] = useState<string | null>(null);
  const text = schema ?? (full.data?.schema === undefined ? "" : JSON.stringify(full.data.schema, null, 2));
  const version = full.data?.version ?? def.version;

  const save = useMutation({
    mutationFn: (body: ServiceDefinitionPatch) => api.serviceRequests.updateDefinition(def.id, body),
    onSuccess: (d) => {
      upsertInList(qc, qk.serviceDefinitions, d);
      qc.setQueryData(qk.serviceDefinition(def.id), d);
      onClose();
    },
    onError: (e) => setError(errorMessage(e)),
  });
  const submit = () => {
    const body: ServiceDefinitionPatch = { name: name.trim(), description };
    // The form goes only when it was edited, so a rename never makes a version.
    if (schema !== null) {
      try {
        body.schema = JSON.parse(schema);
      } catch (e) {
        return setError(t("edit.jsonInvalid", { error: (e as Error).message }));
      }
      body.summary = summary.trim() || undefined;
    }
    setError(null);
    save.mutate(body);
  };

  return (
    <Dialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={t("edit.title")}
      description={t("edit.current", { n: version })}
      size="xl"
      footer={
        <>
          <Button onClick={onClose}>{t("edit.cancel")}</Button>
          <Button variant="primary" disabled={!name.trim() || full.isLoading} loading={save.isPending} onClick={submit}>
            {t("edit.save")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        <Field label={t("edit.name")}>{(p) => <TextInput {...p} maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
        <Field label={t("edit.descriptionLabel")} optional>
          {(p) => <Textarea {...p} maxLength={500} rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />}
        </Field>
        <Field label={t("edit.schema")} hint={t("edit.schemaHint")}>
          {(p) => (
            <Textarea {...p} className="mono min-h-[260px] text-[12px]" spellCheck={false} value={text} onChange={(e) => setSchema(e.target.value)} />
          )}
        </Field>
        {schema !== null && (
          <Field label={t("edit.summary")} optional>
            {(p) => <TextInput {...p} maxLength={300} value={summary} onChange={(e) => setSummary(e.target.value)} />}
          </Field>
        )}
        {error && (
          <p role="alert" className="whitespace-pre-wrap text-[12.5px] text-danger-fg">
            {error}
          </p>
        )}
      </div>
    </Dialog>
  );
}

/** Who may reveal sealed personal data. Reaching a ticket never grants it; an administrator names the people. */
function RevealGrants() {
  const { t } = useTranslation("serviceRequests");
  const qc = useQueryClient();
  const grants = useQuery(q.serviceRevealGrants());
  const members = useQuery(q.members());
  const [pick, setPick] = useState(NONE);
  const [error, setError] = useState<string | null>(null);
  const done = () => void qc.invalidateQueries({ queryKey: ["serviceRevealGrants"] });
  const onError = (e: unknown) => setError(errorMessage(e));
  const grant = useMutation({ mutationFn: (id: string) => api.serviceRequests.grantReveal(id), onSuccess: () => { setError(null); setPick(NONE); done(); }, onError });
  const revoke = useMutation({ mutationFn: (id: string) => api.serviceRequests.revokeReveal(id), onSuccess: () => { setError(null); done(); }, onError });
  const granted = new Set((grants.data ?? []).map((g) => g.user_id));
  const options = [
    { value: NONE, label: t("reveal.pickMember") },
    ...(members.data ?? []).filter((m) => m.role !== "viewer" && !m.suspended_at && !granted.has(m.user.id)).map((m) => ({ value: m.user.id, label: m.user.name })),
  ];
  return (
    <Section
      flush
      title={t("reveal.grantsTitle")}
      description={t("reveal.grantsDescription")}
      actions={
        <div className="flex items-center gap-2">
          <Select size="sm" className="w-48" aria-label={t("reveal.pickMember")} value={pick} options={options} onChange={setPick} />
          <Button size="sm" disabled={pick === NONE} loading={grant.isPending} onClick={() => grant.mutate(pick)}>
            {t("reveal.grant")}
          </Button>
        </div>
      }
    >
      {error && <p role="alert" className="px-4 py-2 text-[12.5px] text-danger">{error}</p>}
      {!grants.data?.length ? (
        <p className="px-4 py-3 text-[13px] text-fg-3">{t("reveal.grantsEmpty")}</p>
      ) : (
        <ul className="divide-y divide-line-soft">
          {grants.data.map((g) => (
            <li key={g.user_id} className="flex items-center justify-between gap-3 px-4 py-2.5 text-[13px]" data-testid="reveal-grant">
              {g.name}
              <Button size="sm" variant="ghost" loading={revoke.isPending && revoke.variables === g.user_id} onClick={() => revoke.mutate(g.user_id)}>
                {t("reveal.revoke")}
              </Button>
            </li>
          ))}
        </ul>
      )}
    </Section>
  );
}
