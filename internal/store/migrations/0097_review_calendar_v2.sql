-- 新安排采用延长后的日历间隔。已有安排保留到期时间及当时规则。
DROP TRIGGER review_item_schedule;
CREATE TRIGGER review_item_schedule AFTER INSERT ON learning_review_items BEGIN
 INSERT INTO review_schedules(item_id,rule_version) VALUES(NEW.id,'review-calendar-v2');
END;
