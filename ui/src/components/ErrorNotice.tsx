import { errorMessage } from "@/api/client";
import { Alert } from "@/components/ui/alert";

/** ErrorNotice shows the server's message for a failed request. */
export function ErrorNotice({ error }: { error: unknown }) {
  if (error === null || error === undefined) return null;
  return <Alert>{errorMessage(error)}</Alert>;
}
