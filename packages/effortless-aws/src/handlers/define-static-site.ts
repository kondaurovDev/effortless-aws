/** Any branded handler a route can point to: an API or a bucket */
type AnyRoutableHandler = { readonly __brand: string };

/** SEO options for auto-generating sitemap.xml and robots.txt */
export type StaticSiteSeo = {
  /** Sitemap filename (e.g. "sitemap.xml", "sitemap-v2.xml") */
  sitemap: string;
};

/**
 * Configuration for a static site (S3 + CloudFront)
 */
export type StaticSiteConfig = {
  /** Directory containing the static site files, relative to project root */
  dir: string;
  /** Default file for directory requests (default: "index.html") */
  index?: string;
  /** Shell command to run before deploy to generate site content (e.g., "npx astro build") */
  build?: string;
  /** Path to a custom error page relative to `dir`.
   * - If set to the same value as `index` (e.g. "index.html"), enables SPA mode:
   *   all paths that don't match a file are served with `index.html` (HTTP 200), letting the client-side router handle them.
   * - If set to a different file (e.g. "404.html"), that file is served with HTTP 404 for missing paths.
   * - If omitted, a default 404 page is auto-generated. */
  errorPage?: string;
  /** Custom domain name. Accepts a string (same domain for all stages) or a Record mapping stage names to domains (e.g., `{ prod: "example.com", dev: "dev.example.com" }`). Requires an ACM certificate in us-east-1. If the cert also covers www, a 301 redirect from www to non-www is set up automatically. */
  domain?: string | Record<string, string>;
  /** SEO: auto-generate sitemap.xml and robots.txt at deploy time */
  seo?: StaticSiteSeo;
};

/** Route entry stored on the static site handler */
type StaticSiteRouteEntry = {
  pattern: string;
  origin: AnyRoutableHandler;
  access?: "private" | "public";
};

/**
 * Internal handler object created by defineStaticSite
 * @internal
 */
export type StaticSiteHandler = {
  readonly __brand: "effortless-static-site";
  readonly __spec: StaticSiteConfig;
  readonly routes: StaticSiteRouteEntry[];
};

/** Builder for configuring a static site before calling `.build()` */
export type StaticSiteBuilder = {
  route(pattern: string, origin: AnyRoutableHandler, opts?: { access?: "private" | "public" }): StaticSiteBuilder;
  build(): StaticSiteHandler;
};

/**
 * Deploy a static site via S3 + CloudFront CDN, with optional API and bucket route overrides.
 *
 * @see {@link https://effortless-aws.website/definitions/#definestaticsite | defineStaticSite reference}
 *
 * @param options - Static site configuration: directory, optional SPA mode, build command, domain
 * @returns Builder with `.route()` and `.build()` methods
 */
export function defineStaticSite(options: StaticSiteConfig): StaticSiteBuilder {
  const state = {
    spec: { ...options },
    routes: [] as StaticSiteRouteEntry[],
  };

  const builder = {
    route(pattern: string, origin: AnyRoutableHandler, opts?: { access?: "private" | "public" }) {
      state.routes.push({ pattern, origin, ...(opts?.access ? { access: opts.access } : {}) });
      return builder;
    },
    build(): StaticSiteHandler {
      return {
        __brand: "effortless-static-site",
        __spec: state.spec,
        routes: state.routes,
      };
    },
  };

  return builder;
}
