#!/bin/sh
# Says which version answers and since when there is data, so that a
# deployment, a rollback and a restore can be told apart from the outside.
echo "$TRIAL_VERSION" >>"$STATE_DIRECTORY/visits"
printf 'Content-Type: text/plain\r\nCache-Control: no-store\r\n\r\n'
echo "Galactus trial: version $TRIAL_VERSION, data since $(cat "$STATE_DIRECTORY/born"), $(wc -l <"$STATE_DIRECTORY/visits") visits"
