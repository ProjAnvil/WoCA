// Saved-connection presentation helpers shared by the ConnectView shell
// (status notes) and the saved-profile rows (display labels).
import type { ProfileSummary } from '../bridge'

// The row's label: the URL's host when parseable, the raw URL otherwise.
export function profileLabel(profile: ProfileSummary): string {
  try {
    return new URL(profile.server_url).host
  } catch {
    return profile.server_url
  }
}
