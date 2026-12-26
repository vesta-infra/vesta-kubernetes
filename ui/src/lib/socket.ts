/**
 * Open a WebSocket to the API as the signed-in user.
 *
 * Browsers cannot set headers on a WebSocket, so the token goes in the subprotocol list.
 * It must not go in the URL: every proxy on the way may log that.
 */
export function openSocket(path: string): WebSocket {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  const token = localStorage.getItem('vesta-token')
  return new WebSocket(
    `${proto}//${window.location.host}${path}`,
    token ? ['vesta', `vesta.token.${token}`] : ['vesta'],
  )
}
