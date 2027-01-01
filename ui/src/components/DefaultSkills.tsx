import { useQuery } from "@tanstack/react-query";
import { unwrap, useApi, useMe } from "@/api/queries";
import { useSkillWrite } from "@/api/skillQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Button } from "@/components/ui/button";

/** DefaultSkills are the skills shipped with the gateway. None runs until added and used. */
export function DefaultSkills({ onOpen, onCopy }: { onOpen: (id: string) => void; onCopy: (skillMd: string) => void }) {
  const api = useApi();
  const me = useMe().data;
  const list = useQuery({
    queryKey: ["skills", "defaults"],
    enabled: me !== undefined && me.role !== "viewer",
    queryFn: async () => unwrap(await api.GET("/default-skills")).data,
  });
  const add = useSkillWrite(async (a, name: string) => unwrap(await a.POST("/default-skills/{name}", { params: { path: { name } } })));
  if (!list.data?.length) return <ErrorNotice error={list.error} />;
  return (
    <section aria-label="Default skills" className="space-y-2">
      <h2 className="font-semibold">Default skills</h2>
      <p className="text-sm text-muted">Shipped with the gateway. None runs until you start it or attach it to a key.</p>
      <ul className="space-y-2">
        {list.data.map((d) => (
          <li key={d.name} className="flex flex-wrap items-center gap-3 rounded-lg border border-line p-3 text-sm">
            <span className="font-mono">{d.name}</span>
            <span className="flex-1 text-muted">{d.description}</span>
            {d.skill_id !== "" ? (
              <Button type="button" variant="outline" size="sm" onClick={() => onOpen(d.skill_id)}>
                Open {d.name}
              </Button>
            ) : (
              me?.role === "admin" && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={add.isPending}
                  onClick={() => add.mutate(d.name, { onSuccess: (s) => s && onOpen(s.id) })}
                >
                  Add {d.name}
                </Button>
              )
            )}
            <Button type="button" variant="outline" size="sm" onClick={() => onCopy(d.skill_md.replace(`name: ${d.name}`, `name: my-${d.name}`))}>
              Copy {d.name}
            </Button>
          </li>
        ))}
      </ul>
      <ErrorNotice error={add.error} />
    </section>
  );
}
