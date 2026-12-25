'use strict';

// Desktop may import the entry point and leave optional fields unexpanded.
for (const key of ['api_id', 'api_hash']) {
  const env = 'GRAMCREW_TELEGRAM_' + key.toUpperCase();
  if (['undefined', '\x24{user_config.' + key + '}'].includes(process.env[env])) {
    delete process.env[env];
  }
}

require('./gramcrew.js').main(['mcp'], true).catch((err) => {
  console.error(err.message);
  process.exit(1);
});
