import { defineStaticSite } from "effortless-aws";
import { siteApi2 } from "./api";

// The routed handler comes from another file: resolution has to follow the
// import, not compare identifiers within one file.
export const crossFileSite = defineStaticSite({ dir: "site" })
  .route("/site-api/*", siteApi2)
  .build();
