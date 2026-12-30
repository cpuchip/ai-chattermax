// Single place for call media caps so server/traffic updates only touch this file.
// Camera: at most 960x540 @ ~0.9 Mbit/s, smaller simulcast layers when shown small.
// Shown window/screen: at most 1080p, 15 fps, ~2 Mbit/s, no computer audio.
// Adaptive stream + dynacast ensure nothing is sent that nobody looks at.

export const CALL_MEDIA_LIMITS = {
  maxParticipants: 4,
  camera: {
    width: 960,
    height: 540,
    frameRate: 24,
    maxBitrate: 900_000,
    simulcastLayers: [
      { width: 320, height: 180, frameRate: 15, maxBitrate: 180_000 },
      { width: 640, height: 360, frameRate: 20, maxBitrate: 450_000 },
    ],
  },
  screen: {
    width: 1920,
    height: 1080,
    frameRate: 15,
    maxBitrate: 2_000_000,
    audio: false as const,
  },
  audio: {
    echoCancellation: true,
    noiseSuppression: true,
    autoGainControl: true,
  },
  adaptiveStream: true,
  dynacast: true,
} as const
