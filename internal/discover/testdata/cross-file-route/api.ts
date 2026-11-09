import { defineApi } from "effortless-aws";

// An API handler in its own file, routed by site.ts.
export const siteApi2 = defineApi({ basePath: "/site-api" })
  .get({ path: "/ping", public: true }, async ({ ok }) => ok({ pong: true }));
