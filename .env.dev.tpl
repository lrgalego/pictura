# Local development secrets, as 1Password references rather than values.
#
# The counterpart to .env.production.tpl, pointing at a *different* vault item
# holding a *different* key: a key used on a laptop travels through shells,
# scrollback and screen shares, and this split means the one that does cannot
# be used against the production account. `shipyard doctor` warns when the two
# items hold the same value.
#
# Use it for anything that needs the key locally:
#
#   op run --env-file=.env.dev.tpl -- go run ./cmd/server
#   op run --env-file=.env.dev.tpl -- $SHELL      # a whole session
#
META_API_KEY=op://pictura/meta-ai-api-dev/credential

# Text to speech for read-aloud. Meta's Model API has no speech synthesis;
# ElevenLabs (restricted key: TTS, voices read, forced alignment, models,
# user) supplies the voices and the per-word timings.
ELEVENLABS_API_KEY=op://pictura/elevenlabs-api-dev/credential

# OpenAI does every text step (GPT-6 Luna): it reads the script, designs
# the cast and the world, plans the storyboard, casts the voices and reads
# the lettering and the sounds off every drawn page. Without it Muse Spark
# does them, slower and for many times the price.
OPENAI_API_KEY=op://pictura/openai-dev/credential

# OpenRouter stands in when OpenAI fails a text step twice: Claude Haiku
# does it, from hosts that do not keep what they are sent. Without it such
# a step fails. One key serves
# development and production for now.
OPENROUTER_API_KEY=op://pictura/openrouter-api/credential

# Gemini: stories that picked a Gemini model for a role, back when each step
# offered a choice, keep using it. Without the key they use Meta and
# ElevenLabs like every other story.
GEMINI_API_KEY=op://pictura/Gemini API/api-key
