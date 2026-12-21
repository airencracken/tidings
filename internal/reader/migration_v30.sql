-- Schema 30: trial follows, which end by themselves.
--
-- A trial is an ordinary subscription with an end date. ended=0 is a trial
-- still running and always has a subscription; when it runs out the
-- subscription is deleted and the row stays for a while with ended=1, so
-- the member can see what stopped and follow it after all. The triggers
-- hold that rule for every way a subscription is added or removed.
CREATE TABLE IF NOT EXISTS source_trials (
 user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 feed_id INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
 ends INTEGER NOT NULL CHECK(ends > 0),
 ended INTEGER NOT NULL DEFAULT 0 CHECK(ended IN (0,1)),
 PRIMARY KEY(user_id, feed_id)
);
CREATE INDEX IF NOT EXISTS source_trials_due ON source_trials(ended, ends);
CREATE TRIGGER IF NOT EXISTS source_trial_unfollowed AFTER DELETE ON subscriptions
BEGIN
 DELETE FROM source_trials WHERE user_id=OLD.user_id AND feed_id=OLD.feed_id AND ended=0;
END;
CREATE TRIGGER IF NOT EXISTS source_trial_followed_again AFTER INSERT ON subscriptions
BEGIN
 DELETE FROM source_trials WHERE user_id=NEW.user_id AND feed_id=NEW.feed_id AND ended=1;
END;
