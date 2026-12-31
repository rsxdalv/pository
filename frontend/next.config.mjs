// Opt-in static export for the Go server (POSITORY_FRONTEND_DIR), which serves
// the dashboard and the API from one origin. Unset, as in the pository-frontend
// package, the configuration is what it always was.
const staticExport = process.env.POSITORY_STATIC_EXPORT === "1";

/** @type {import('next').NextConfig} */
const nextConfig = {
  reactStrictMode: true,
  ...(staticExport ? { output: "export", env: { NEXT_PUBLIC_SAME_ORIGIN: "1" } } : {}),
};

export default nextConfig;
