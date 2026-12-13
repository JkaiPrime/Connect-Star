// Settings > Teams (admins): how departments isolate work (contracts/teams.md "Strict departments"
// and "Global reading"), and each person's effective access. Reads and one switch; the teams
// themselves are edited on their own pages.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Row, Section } from "@/components/layout";
import { Switch } from "@/components/ui/switch";
import { toast } from "@/components/ui/toast";
import { api } from "@/lib/api/endpoints";
import { q, qk } from "@/lib/queries";

export function AccessPolicy() {
  const { t } = useTranslation("settingsTeams");
  const qc = useQueryClient();
  const { data: policy } = useQuery({ queryKey: qk.of("access-policy"), queryFn: () => api.accessPolicy.get() });
  const { data: teams } = useQuery(q.teams());
  const { data: members } = useQuery(q.members());
  const strict = useMutation({
    mutationFn: (on: boolean) => api.accessPolicy.setStrict(on),
    onSuccess: (x) => {
      qc.setQueryData(qk.of("access-policy"), x);
      void qc.invalidateQueries({ queryKey: qk.scope() });
      toast.success(t("access.saved"));
    },
    onError: (e) => toast.error(e),
  });
  if (!policy) return null;
  const teamName = new Map((teams ?? []).map((x) => [x.id, x.name]));
  const person = new Map((members ?? []).map((m) => [m.user.id, m.user.name]));
  return (
    <Section title={t("access.title")} description={t("access.hint")}>
      <Row label={t("access.strict")} description={t("access.strictHint", { triage: policy.triage_team_id ? (teamName.get(policy.triage_team_id) ?? "") : t("access.noTriage") })}>
        <Switch aria-label={t("access.strict")} checked={policy.strict_departments} disabled={strict.isPending} onCheckedChange={(on) => strict.mutate(on)} />
      </Row>
      <div className="overflow-x-auto py-3">
        <table className="w-full text-left text-sm">
          <caption className="sr-only">{t("access.effective")}</caption>
          <thead>
            <tr className="text-fg-3">
              <th scope="col" className="py-1.5 pr-4 font-medium">{t("access.person")}</th>
              <th scope="col" className="py-1.5 pr-4 font-medium">{t("access.departments")}</th>
              <th scope="col" className="py-1.5 font-medium">{t("access.global")}</th>
            </tr>
          </thead>
          <tbody>
            {policy.members.map((m) => (
              <tr key={m.user_id} className="border-t border-line-soft">
                <th scope="row" className="py-1.5 pr-4 font-normal"><bdi>{person.get(m.user_id) ?? m.user_id}</bdi></th>
                <td className="py-1.5 pr-4 text-fg-2">{m.teams.length ? m.teams.map((x) => teamName.get(x.user_id) ?? "").filter(Boolean).join(", ") : t("access.none")}</td>
                <td className="py-1.5">{m.global_read ? t("access.readsAll") : t("access.no")}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Section>
  );
}
