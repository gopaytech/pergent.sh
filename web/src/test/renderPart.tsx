import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import type { Me } from "../api";
import { MeContext } from "../layout/me";
import { ssoAdmin } from "./fixtures";

// renderPart renders one component that reads and writes the API, without the
// app around it. It returns the query cache's client with the render result.
export function renderPart(ui: ReactNode, me: Me = ssoAdmin) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  });
  const result = render(ui, {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>
        <MeContext.Provider value={me}>{children}</MeContext.Provider>
      </QueryClientProvider>
    ),
  });
  return { ...result, client };
}
