/**
 * How the HTTP tests start the server. Set POSITORY_SERVER_BIN to run them
 * against another implementation, such as the Go binary built from go/.
 */
export function serverCommand(configPath: string): string[] {
  const bin = process.env.POSITORY_SERVER_BIN;
  return bin ? [bin, configPath] : ["node", "--import=tsx", "src/index.ts", configPath];
}
