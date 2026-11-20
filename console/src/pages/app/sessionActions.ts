import { useMutation, useQueryClient } from "@tanstack/react-query";
import { seg } from "../../api/client";
import { client } from "../../api/runtime";
import * as s from "../../api/schemas";

/** Ends one session (admins and owners); the API settles it and records the request. */
export function useEndSession(org: string, app: string, session: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: () => client.send("POST", `/v1/orgs/${seg(org)}/apps/${seg(app)}/sessions/${seg(session)}/end`, s.nothing),
    onSettled: () => {
      for (const group of ["session", "sessions", "summary"]) void queries.invalidateQueries({ queryKey: [group, org] });
    },
  });
}
