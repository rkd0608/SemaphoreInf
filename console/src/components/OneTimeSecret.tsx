import { Copy, Modal, Notice } from "./ui";

/**
 * Shows a token the API returns once. It can only be closed with its button, so a stray click or
 * Escape cannot lose it. Callers clear their copy, and the request state that held it, on close.
 */
export function OneTimeSecret({ title, value, hint, onClose }: { title: string; value: string | null; hint: string; onClose: () => void }) {
  return (
    <Modal
      open={value !== null}
      dismissible={false}
      onClose={onClose}
      title={title}
      description={hint}
      footer={
        <button className="btn btn-primary" type="button" onClick={onClose}>
          I have saved it
        </button>
      }
    >
      <div className="secret">
        <code>
          <Copy value={value ?? ""} />
        </code>
      </div>
      <Notice tone="warn">This is shown once. Semaphore stores only a hash, so it cannot be shown again.</Notice>
    </Modal>
  );
}
