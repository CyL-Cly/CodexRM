const clips = { start: 'start', done: 'done', fail: 'fail', notify: 'codex-notification' }

export async function playSound(name, { soundsEnabled, soundVolume }, preview = false) {
  if ((!soundsEnabled && !preview) || !Object.hasOwn(clips, name) || !Number(soundVolume)) return
  try {
    const clip = new Audio(new URL('./assets/audio/' + clips[name] + '.wav', import.meta.url).href)
    clip.volume = Math.max(0, Math.min(1, Number(soundVolume)))
    await clip.play()
  } catch (error) {
    // Automatic playback can be blocked until the first user gesture.
    if (preview) throw error
  }
}
