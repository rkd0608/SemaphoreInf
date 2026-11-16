import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";
import { Icon } from "./Icon";
import { errorText } from "./ui";

interface Toast {
  readonly id: number;
  readonly tone: "good" | "bad";
  readonly text: string;
}
interface Toaster {
  readonly ok: (text: string) => void;
  readonly fail: (error: unknown) => void;
}

const ToastContext = createContext<Toaster>({ ok: () => undefined, fail: () => undefined });
export const useToast = (): Toaster => useContext(ToastContext);

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<readonly Toast[]>([]);
  const push = useCallback((tone: Toast["tone"], text: string) => {
    const id = Date.now() + Math.random();
    setToasts((list) => [...list.slice(-3), { id, tone, text }]);
    setTimeout(() => setToasts((list) => list.filter((t) => t.id !== id)), tone === "bad" ? 7000 : 3600);
  }, []);
  const api = useMemo<Toaster>(() => ({ ok: (text) => push("good", text), fail: (error) => push("bad", errorText(error)) }), [push]);
  return (
    <ToastContext.Provider value={api}>
      {children}
      <div className="toasts" role="status" aria-live="polite">
        {toasts.map((t) => (
          <div key={t.id} className="toast" data-tone={t.tone}>
            <Icon name={t.tone === "good" ? "check" : "alert"} />
            {t.text}
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}
