import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { RouterProvider, createMemoryRouter, useLocation, useNavigate, type NavigateFunction } from "react-router";

import App from "../App";
import { FoldsStartOpen } from "../Fold";

// Location shows the router's current path, for tests that check where a
// page sent the user.
function Location() {
  const loc = useLocation();
  return <output data-testid="location">{loc.pathname + loc.search}</output>;
}

// Go hands the router's navigate to the test, for moving between pages
// without a link (two cached pages of the same route).
function Go({ into }: { into: { go: NavigateFunction } }) {
  into.go = useNavigate();
  return null;
}

// renderApp renders the whole app at path, with a fresh query cache and no
// retries; it returns the cache's client, a go(path) that navigates and a
// back() that is the browser's Back, with the render result.
// unfolded starts every folding card open, for a test about what is inside one.
export function renderApp(path: string, { unfolded = false }: { unfolded?: boolean } = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  });
  const nav: { go: NavigateFunction } = { go: () => undefined };
  // A data router as main.tsx has, so useBlocker works in tests too.
  const router = createMemoryRouter(
    [
      {
        path: "*",
        element: (
          <>
            <App />
            <Location />
            <Go into={nav} />
          </>
        ),
      },
    ],
    { initialEntries: [path] },
  );
  const result = render(
    <QueryClientProvider client={client}>
      <FoldsStartOpen.Provider value={unfolded}>
        <RouterProvider router={router} />
      </FoldsStartOpen.Provider>
    </QueryClientProvider>,
  );
  return { ...result, client, go: (to: string) => void nav.go(to), back: () => void nav.go(-1) };
}
