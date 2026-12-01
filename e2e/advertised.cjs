/* What a fixture service says it takes of what the page may ask for: a permission mode on a Claude Code or local
   session ('claude'), a Codex sandbox and approvals ('codex', for a service that has Codex at all), and a run begun
   from a session ('runsFrom'). Each is advertised unless a test names it in `off`, which leaves the key out as a
   service older than the page does. */
const OFF = ['claude', 'codex', 'runsFrom']

function advertise(data, off = []) {
  const unknown = off.filter(name => !OFF.includes(name))
  if (unknown.length) throw new Error(`Nothing to switch off called ${unknown.join(', ')}`)
  const capabilities = data.capabilities = { ...data.capabilities }
  if (!off.includes('claude')) capabilities.claude = { ...capabilities.claude, permissions: true }
  if (!off.includes('codex') && capabilities.codex) capabilities.codex = { ...capabilities.codex, permissions: true }
  if (!off.includes('runsFrom')) data.runsFrom = true
  return data
}

module.exports = { advertise }
