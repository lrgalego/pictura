# Production secrets as 1Password references rather than values.
#
# This file is COMMITTED, and safe to commit: an op:// reference is an
# address, not a credential. `shipyard deploy` re-execs itself under
# `op run --env-file=` with this file, resolves each reference into the
# deploy process's environment, and streams the values to the VM — nothing
# ever touches disk on this machine.
#
# One variable per line. The first variable doubles as the sentinel shipyard
# uses to detect that resolution happened. Example:
#
META_API_KEY=op://pictura/meta-ai-api/credential
#
# The registry read token (docker login for ghcr.io/lrgalego/pictura) resolves the
# same way — create the item, then keep this line:
SHIPYARD_REGISTRY_TOKEN=op://pictura/github-registry/token

# Image storage. With these four set the app keeps every generated image in
# a Cloudflare R2 bucket and serves it through short-lived signed URLs, so
# the VM's disk and the tunnel never carry image bytes. Leave them unset to
# keep images on the machine under /data/images.
R2_ACCOUNT_ID=op://pictura/cloudflare-r2/account id
R2_ACCESS_KEY_ID=op://pictura/cloudflare-r2/access key id
R2_SECRET_ACCESS_KEY=op://pictura/cloudflare-r2/secret access key
R2_BUCKET=pictura-media

# Text to speech for read-aloud (Meta's Model API has no speech synthesis).
# A restricted ElevenLabs key: text to speech, voices read, forced
# alignment, models, user. Without it the app falls back to placeholder
# tones, so keep this line.
ELEVENLABS_API_KEY=op://pictura/elevenlabs-api/credential

# OpenAI reads the lettering off every drawn page (GPT-6 Luna). Without it
# Muse Spark reads the pages, slower and for many times the price.
OPENAI_API_KEY=op://pictura/openai-prod/credential

# OpenRouter stands in when OpenAI fails to read a page twice: Claude Haiku
# reads it, from hosts that do not keep what they are sent. Without it such a page
# fails. One key serves development and production for now.
OPENROUTER_API_KEY=op://pictura/openrouter-api/credential

# Gemini: stories that picked a Gemini model for a role, back when each step
# offered a choice, keep using it. Without the key they use Meta and
# ElevenLabs like every other story.
GEMINI_API_KEY=op://pictura/Gemini API/api-key
