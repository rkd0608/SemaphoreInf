import { useEffect, useState } from "react";
import { useAppOutput, useSetAppOutput } from "../../api/hooks";
import { useToast } from "../../components/toast";
import { Card, errorText, LoadError, Notice, SkeletonRows } from "../../components/ui";
import { can } from "../../lib/permissions";
import { useAppContext } from "./AppLayout";

const MAX_HOURS = 720;

export function AppSettings() {
  const { org, app } = useAppContext();
  const setting = useAppOutput(org.id, app.app);
  const save = useSetAppOutput(org.id, app.app);
  const toast = useToast();
  const [hours, setHours] = useState("");
  useEffect(() => {
    if (setting.data) setHours(String(setting.data.retention_hours));
  }, [setting.data]);
  const mayEdit = can(org.role, "deploy");
  const parsed = Number(hours);
  const valid = hours.trim() !== "" && Number.isInteger(parsed) && parsed >= 0 && parsed <= MAX_HOURS;
  const changed = setting.data !== undefined && parsed !== setting.data.retention_hours;

  return (
    <div className="stack" style={{ maxWidth: 680 }}>
      <Card title="App output retention">
        {setting.isPending ? (
          <SkeletonRows rows={2} />
        ) : setting.isError ? (
          <LoadError error={setting.error} retry={() => void setting.refetch()} />
        ) : (
          <form
            className="stack"
            onSubmit={(e) => {
              e.preventDefault();
              if (!valid) return;
              save.mutate(parsed, { onSuccess: () => toast.ok(parsed === 0 ? "App output is off. Stored output was deleted." : `App output is kept for ${parsed} hours.`) });
            }}
          >
            <p className="muted">
              Semaphore does not keep what your app prints unless you turn this on. When it is on, recent output is stored for the time you set and shown under Logs and in failure reports. Your app may print user data or secrets, so choose the shortest time that is useful.
            </p>
            <label className="field" style={{ maxWidth: 220 }}>
              <span>Keep output for (hours)</span>
              <input className="input num" inputMode="numeric" value={hours} disabled={!mayEdit} aria-invalid={!valid} onChange={(e) => setHours(e.target.value)} />
              <small>0 turns it off. The most is {MAX_HOURS} hours (30 days).</small>
            </label>
            {parsed === 0 && changed && valid && <Notice tone="warn">Setting this to 0 deletes the output already stored for this app.</Notice>}
            {save.isError && <div className="form-error">{errorText(save.error)}</div>}
            {mayEdit ? (
              <div>
                <button className="btn btn-primary" type="submit" disabled={!valid || !changed || save.isPending}>
                  {save.isPending ? "Saving…" : "Save"}
                </button>
              </div>
            ) : (
              <p className="faint">Your role ({org.role}) cannot change this.</p>
            )}
          </form>
        )}
      </Card>
    </div>
  );
}
